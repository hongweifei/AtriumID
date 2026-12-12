//! Central audit delivery. An archive read is refused when its audit record cannot be written.

use anyhow::{bail, Context, Result};
use serde_json::{json, Value};

use crate::config::Config;

/// Appends one audit record to the account server chain.
pub async fn record(
    config: &Config,
    action: &str,
    target_type: &str,
    target_id: &str,
    detail: Value,
) -> Result<()> {
    let url = config
        .account_server_url
        .join("/admin/v1/audit/ingest")
        .context("账号服务器审计地址无法拼接")?;
    let payload = json!({
        "actor": "archiver",
        "action": action,
        "target_type": target_type,
        "target_id": target_id,
        "outcome": "success",
        "detail": detail,
    });
    let response = reqwest::Client::new()
        .post(url)
        .bearer_auth(&config.audit_token)
        .json(&payload)
        .send()
        .await
        .context("投递审计记录失败")?;
    if !response.status().is_success() {
        let status = response.status();
        let body = response.text().await.unwrap_or_default();
        bail!("账号服务器拒绝审计记录：{status} {body}");
    }
    Ok(())
}
