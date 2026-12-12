//! Read-only search API of the archive.

use std::sync::Arc;

use axum::{
    extract::{Query, State},
    http::{HeaderMap, StatusCode},
    response::{IntoResponse, Response},
    routing::get,
    Json, Router,
};
use chrono::{DateTime, Utc};
use serde::Deserialize;
use serde_json::json;
use subtle::ConstantTimeEq;

use crate::{
    archive::{ArchiveStore, SearchFilter},
    audit,
    config::Config,
};

/// Shared state of the API.
#[derive(Clone)]
pub struct AppState {
    pub config: Arc<Config>,
    pub store: ArchiveStore,
    pub tenant_id: uuid::Uuid,
}

/// Query parameters of the search endpoint.
#[derive(Deserialize)]
pub struct SearchParams {
    pub q: Option<String>,
    pub room_id: Option<String>,
    pub sender: Option<String>,
    pub from: Option<String>,
    pub to: Option<String>,
    pub limit: Option<i64>,
}

/// Builds the archive API router.
pub fn router(state: AppState) -> Router {
    Router::new()
        .route("/healthz", get(health))
        .route("/archive/search", get(search))
        .route("/archive/stats", get(stats))
        .with_state(state)
}

fn authorised(headers: &HeaderMap, expected: &str) -> bool {
    let Some(value) = headers.get(axum::http::header::AUTHORIZATION) else {
        return false;
    };
    let Ok(value) = value.to_str() else {
        return false;
    };
    let Some(token) = value.strip_prefix("Bearer ") else {
        return false;
    };
    token.as_bytes().ct_eq(expected.as_bytes()).into()
}

async fn health(State(state): State<AppState>) -> Response {
    match state.store.count(state.tenant_id).await {
        Ok(_) => (StatusCode::OK, Json(json!({"status": "ok"}))).into_response(),
        Err(error) => {
            tracing::error!(%error, "健康检查失败");
            (
                StatusCode::SERVICE_UNAVAILABLE,
                Json(json!({"status": "unavailable"})),
            )
                .into_response()
        }
    }
}

fn parse_time(raw: &Option<String>) -> Result<Option<DateTime<Utc>>, String> {
    match raw {
        None => Ok(None),
        Some(value) => DateTime::parse_from_rfc3339(value)
            .map(|parsed| Some(parsed.with_timezone(&Utc)))
            .map_err(|_| format!("时间参数不是 RFC3339 格式：{value}")),
    }
}

async fn search(
    State(state): State<AppState>,
    headers: HeaderMap,
    Query(params): Query<SearchParams>,
) -> Response {
    if !authorised(&headers, &state.config.api_token) {
        return (
            StatusCode::UNAUTHORIZED,
            Json(json!({"error": "缺少有效凭据"})),
        )
            .into_response();
    }
    let from = match parse_time(&params.from) {
        Ok(value) => value,
        Err(message) => {
            return (StatusCode::BAD_REQUEST, Json(json!({"error": message}))).into_response()
        }
    };
    let to = match parse_time(&params.to) {
        Ok(value) => value,
        Err(message) => {
            return (StatusCode::BAD_REQUEST, Json(json!({"error": message}))).into_response()
        }
    };
    let filter = SearchFilter {
        tenant_id: state.tenant_id,
        query: params.q.clone(),
        room_id: params.room_id.clone(),
        sender: params.sender.clone(),
        from,
        to,
        limit: params.limit.unwrap_or(50),
    };
    let hits = match state.store.search(&filter).await {
        Ok(hits) => hits,
        Err(error) => {
            tracing::error!(%error, "归档检索失败");
            return (
                StatusCode::INTERNAL_SERVER_ERROR,
                Json(json!({"error": "检索失败"})),
            )
                .into_response();
        }
    };
    let detail = json!({
        "query": params.q,
        "room_id": params.room_id,
        "sender": params.sender,
        "from": params.from,
        "to": params.to,
        "results": hits.len(),
    });
    if let Err(error) = audit::record(
        &state.config,
        "archive.search",
        "archive",
        "archive_message",
        detail,
    )
    .await
    {
        tracing::error!(%error, "审计写入失败，拒绝返回归档内容");
        return (
            StatusCode::BAD_GATEWAY,
            Json(json!({"error": "审计通道不可用，归档内容不返回"})),
        )
            .into_response();
    }
    (
        StatusCode::OK,
        Json(json!({"count": hits.len(), "messages": hits})),
    )
        .into_response()
}

async fn stats(State(state): State<AppState>, headers: HeaderMap) -> Response {
    if !authorised(&headers, &state.config.api_token) {
        return (
            StatusCode::UNAUTHORIZED,
            Json(json!({"error": "缺少有效凭据"})),
        )
            .into_response();
    }
    match state.store.count(state.tenant_id).await {
        Ok(count) => (StatusCode::OK, Json(json!({"messages": count}))).into_response(),
        Err(error) => {
            tracing::error!(%error, "归档统计失败");
            (
                StatusCode::INTERNAL_SERVER_ERROR,
                Json(json!({"error": "统计失败"})),
            )
                .into_response()
        }
    }
}

#[cfg(test)]
mod tests {
    use super::authorised;
    use axum::http::{HeaderMap, HeaderValue};

    #[test]
    fn bearer_token_is_checked() {
        let mut headers = HeaderMap::new();
        headers.insert("authorization", HeaderValue::from_static("Bearer secret"));
        assert!(authorised(&headers, "secret"));
        assert!(!authorised(&headers, "other"));
        assert!(!authorised(&HeaderMap::new(), "secret"));
        let mut wrong_scheme = HeaderMap::new();
        wrong_scheme.insert("authorization", HeaderValue::from_static("Basic secret"));
        assert!(!authorised(&wrong_scheme, "secret"));
    }
}
