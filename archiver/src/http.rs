//! Read-only search API of the archive.

use std::sync::Arc;

use axum::{
    body::Body,
    extract::{Path, Query, State},
    http::{header, HeaderMap, HeaderValue, StatusCode},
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
        .route("/archive/attachment/{event_id}", get(attachment))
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

fn sanitize_filename(filename: Option<&str>) -> String {
    filename
        .unwrap_or("attachment")
        .chars()
        .map(|ch| match ch {
            '"' | '\r' | '\n' | '\\' => '_',
            _ => ch,
        })
        .collect()
}

/// Percent-encodes a filename for the RFC 5987 `filename*` parameter, keeping the header
/// ASCII-only even for non-Latin names.
fn encode_filename(value: &str) -> String {
    let mut out = String::with_capacity(value.len());
    for byte in value.bytes() {
        if byte.is_ascii_alphanumeric() || matches!(byte, b'-' | b'.' | b'_' | b'~') {
            out.push(byte as char);
        } else {
            out.push_str(&format!("%{byte:02X}"));
        }
    }
    out
}

async fn attachment(
    State(state): State<AppState>,
    headers: HeaderMap,
    Path(event_id): Path<String>,
) -> Response {
    if !authorised(&headers, &state.config.api_token) {
        return (
            StatusCode::UNAUTHORIZED,
            Json(json!({"error": "缺少有效凭据"})),
        )
            .into_response();
    }
    let archived = match state.store.attachment(state.tenant_id, &event_id).await {
        Ok(Some(archived)) => archived,
        Ok(None) => {
            return (StatusCode::NOT_FOUND, Json(json!({"error": "附件不存在"}))).into_response()
        }
        Err(error) => {
            tracing::error!(%error, event_id = %event_id, "读取归档附件失败");
            return (
                StatusCode::INTERNAL_SERVER_ERROR,
                Json(json!({"error": "读取附件失败"})),
            )
                .into_response();
        }
    };
    if archived.status != "stored" || archived.content.is_none() {
        return (
            StatusCode::CONFLICT,
            Json(json!({
                "error": "附件下载失败，未保存内容",
                "detail": archived.error,
            })),
        )
            .into_response();
    }
    let detail = json!({
        "tenant_id": archived.tenant_id,
        "event_id": archived.event_id,
        "room_id": archived.room_id,
        "sender": archived.sender,
        "sent_at": archived.sent_at,
        "message_type": archived.message_type,
        "filename": archived.filename,
        "content_type": archived.content_type,
        "media_url": archived.media_url,
        "size_bytes": archived.size_bytes,
    });
    if let Err(error) = audit::record(
        &state.config,
        "archive.attachment.read",
        "archive",
        &archived.event_id,
        detail,
    )
    .await
    {
        tracing::error!(%error, "审计写入失败，拒绝返回归档附件");
        return (
            StatusCode::BAD_GATEWAY,
            Json(json!({"error": "审计通道不可用，归档附件不返回"})),
        )
            .into_response();
    }
    let filename = sanitize_filename(archived.filename.as_deref());
    let disposition = HeaderValue::from_str(&format!(
        "attachment; filename*=UTF-8''{}",
        encode_filename(&filename)
    ))
    .unwrap_or_else(|_| HeaderValue::from_static("attachment"));
    let content_type = archived
        .content_type
        .as_deref()
        .unwrap_or("application/octet-stream")
        .parse::<mime::Mime>()
        .unwrap_or(mime::APPLICATION_OCTET_STREAM);
    let mut response = Response::new(Body::from(archived.content.unwrap_or_default()));
    *response.status_mut() = StatusCode::OK;
    response.headers_mut().insert(
        header::CONTENT_TYPE,
        HeaderValue::from_str(content_type.as_ref())
            .unwrap_or_else(|_| HeaderValue::from_static("application/octet-stream")),
    );
    response
        .headers_mut()
        .insert(header::CONTENT_DISPOSITION, disposition);
    response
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
    use super::{authorised, encode_filename, sanitize_filename};
    use axum::http::{HeaderMap, HeaderValue};

    #[test]
    fn attachment_filename_cannot_inject_headers() {
        assert_eq!(sanitize_filename(Some("a\"b\r\nc")), "a_b__c");
        assert_eq!(sanitize_filename(None), "attachment");
        assert_eq!(encode_filename("预算 1.txt"), "%E9%A2%84%E7%AE%97%201.txt");
    }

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
