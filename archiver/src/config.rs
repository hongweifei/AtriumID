//! Environment configuration of the archive participant.

use std::{env, net::SocketAddr, path::PathBuf, time::Duration};

use anyhow::{Context, Result};
use matrix_sdk::ruma::{OwnedDeviceId, OwnedUserId, UserId};
use url::Url;

/// All settings required to run one archive participant for one tenant.
#[derive(Clone, Debug)]
pub struct Config {
    pub homeserver_url: Url,
    pub user_id: OwnedUserId,
    pub device_id: OwnedDeviceId,
    pub access_token: String,
    pub refresh_token: Option<String>,
    pub inviter_mxid: OwnedUserId,
    pub store_path: PathBuf,
    pub store_passphrase: String,
    pub database_url: String,
    pub database_auth_token: Option<String>,
    pub tenant_slug: String,
    pub http_addr: SocketAddr,
    pub api_token: String,
    pub account_server_url: Url,
    pub audit_token: String,
    pub sync_timeout: Duration,
}

fn required(key: &str) -> Result<String> {
    env::var(key).with_context(|| format!("环境变量 {key} 必须设置"))
}

impl Config {
    /// Reads the process environment and fails on the first violation.
    pub fn from_env() -> Result<Self> {
        let homeserver_url = Url::parse(&required("ATRIUM_ARCHIVER_HOMESERVER_URL")?)
            .context("ATRIUM_ARCHIVER_HOMESERVER_URL 不是合法地址")?;
        let user_id = UserId::parse(required("ATRIUM_ARCHIVER_USER_ID")?)
            .context("ATRIUM_ARCHIVER_USER_ID 不是合法用户标识")?
            .to_owned();
        let device_id = OwnedDeviceId::from(required("ATRIUM_ARCHIVER_DEVICE_ID")?.as_str());
        let inviter_mxid = UserId::parse(required("ATRIUM_ARCHIVER_INVITER_MXID")?)
            .context("ATRIUM_ARCHIVER_INVITER_MXID 不是合法用户标识")?
            .to_owned();
        let http_addr = required("ATRIUM_ARCHIVER_HTTP_ADDR")?
            .parse()
            .context("ATRIUM_ARCHIVER_HTTP_ADDR 不是合法监听地址")?;
        let account_server_url = Url::parse(&required("ATRIUM_ARCHIVER_ACCOUNT_SERVER_URL")?)
            .context("ATRIUM_ARCHIVER_ACCOUNT_SERVER_URL 不是合法地址")?;
        let database_url = required("ATRIUM_ARCHIVER_DATABASE_URL")?;
        let database_auth_token = env::var("ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN")
            .ok()
            .map(|value| value.trim().to_owned())
            .filter(|value| !value.is_empty());
        crate::archive::DatabaseTarget::parse(&database_url, database_auth_token.as_deref())?;
        Ok(Self {
            homeserver_url,
            user_id,
            device_id,
            access_token: required("ATRIUM_ARCHIVER_ACCESS_TOKEN")?,
            refresh_token: env::var("ATRIUM_ARCHIVER_REFRESH_TOKEN")
                .ok()
                .filter(|value| !value.is_empty()),
            inviter_mxid,
            store_path: PathBuf::from(required("ATRIUM_ARCHIVER_STORE_PATH")?),
            store_passphrase: required("ATRIUM_ARCHIVER_STORE_PASSPHRASE")?,
            database_url,
            database_auth_token,
            tenant_slug: env::var("ATRIUM_ARCHIVER_TENANT_SLUG")
                .ok()
                .filter(|value| !value.trim().is_empty())
                .unwrap_or_else(|| "default".to_string()),
            http_addr,
            api_token: required("ATRIUM_ARCHIVER_API_TOKEN")?,
            account_server_url,
            audit_token: required("ATRIUM_ARCHIVER_AUDIT_TOKEN")?,
            sync_timeout: Duration::from_secs(30),
        })
    }
}
