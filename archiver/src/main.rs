//! 归档参与者：以组织内普通成员身份加入加密房间，保存可解密的消息，并提供受审计的检索接口。

mod archive;
mod archiver;
mod audit;
mod config;
mod http;

use std::sync::Arc;

use anyhow::{Context, Result};
use tokio::sync::oneshot;
use tracing_subscriber::{layer::SubscriberExt, util::SubscriberInitExt, EnvFilter};

use crate::{archive::ArchiveStore, config::Config, http::AppState};

#[tokio::main]
async fn main() -> Result<()> {
    tracing_subscriber::registry()
        .with(EnvFilter::try_from_default_env().unwrap_or_else(|_| EnvFilter::new("info")))
        .with(tracing_subscriber::fmt::layer().json())
        .init();

    if let Ok(marker) = std::env::var("ATRIUM_ARCHIVER_WAIT_MARKER") {
        if !marker.is_empty() {
            tracing::info!(marker = %marker, "等待配置初始化标记");
            let path = std::path::Path::new(&marker);
            while !path.exists() {
                tokio::select! {
                    _ = tokio::signal::ctrl_c() => return Ok(()),
                    _ = tokio::time::sleep(std::time::Duration::from_secs(1)) => {},
                }
            }
        }
    }
    let config = Arc::new(Config::from_env()?);
    let store = ArchiveStore::connect(&config.database_url, config.database_auth_token.as_deref())
        .await
        .context("归档存储不可用")?;
    let tenant_id = store
        .tenant_id(&config.tenant_slug)
        .await
        .context("无法解析归档租户")?;

    let listener = tokio::net::TcpListener::bind(config.http_addr)
        .await
        .with_context(|| format!("无法监听 {}", config.http_addr))?;
    let router = http::router(AppState {
        config: config.clone(),
        store: store.clone(),
        tenant_id,
    });
    tracing::info!(addr = %config.http_addr, "归档检索接口已启动");

    let (shutdown_tx, shutdown_rx) = oneshot::channel();
    let server = axum::serve(listener, router).with_graceful_shutdown(async {
        let _ = shutdown_rx.await;
    });
    let (archive_stop_tx, archive_stop_rx) = oneshot::channel();
    let participant = tokio::spawn(archiver::run(
        config.clone(),
        store,
        tenant_id,
        archive_stop_rx,
    ));

    tokio::select! {
        result = participant => {
            result.context("归档参与者异常终止")??;
        }
        result = server => {
            result.context("检索接口异常终止")?;
        }
        _ = tokio::signal::ctrl_c() => {
            tracing::info!("收到停止信号");
        }
    }
    let _ = shutdown_tx.send(());
    let _ = archive_stop_tx.send(());
    Ok(())
}
