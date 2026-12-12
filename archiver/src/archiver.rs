//! The archive participant: a normal encrypted-room member that stores what it can decrypt.

use std::sync::Arc;

use anyhow::{Context, Result};
use chrono::{DateTime, Utc};
use matrix_sdk::{
    authentication::matrix::MatrixSession,
    config::SyncSettings,
    ruma::events::room::message::{MessageType, OriginalSyncRoomMessageEvent},
    ruma::OwnedUserId,
    Client, EncryptionState, Room, SessionMeta, SessionTokens,
};
use tokio::sync::oneshot;

use crate::{
    archive::{ArchiveStore, NewMessage},
    config::Config,
};

/// Joins encrypted rooms on invitation and archives every decrypted message.
pub async fn run(
    config: Arc<Config>,
    store: ArchiveStore,
    tenant_id: uuid::Uuid,
    mut shutdown: oneshot::Receiver<()>,
) -> Result<()> {
    let client = Client::builder()
        .homeserver_url(config.homeserver_url.clone())
        .sqlite_store(&config.store_path, Some(&config.store_passphrase))
        .build()
        .await
        .context("无法创建 Matrix 客户端")?;

    let session = MatrixSession {
        meta: SessionMeta {
            user_id: config.user_id.clone(),
            device_id: config.device_id.clone(),
        },
        tokens: SessionTokens {
            access_token: config.access_token.clone(),
            refresh_token: config.refresh_token.clone(),
        },
    };
    client
        .restore_session(session)
        .await
        .context("无法恢复归档参与者会话")?;
    client
        .encryption()
        .wait_for_e2ee_initialization_tasks()
        .await;
    tracing::info!(user = %config.user_id, "归档参与者已就绪");

    let handler_store = store.clone();
    client.add_event_handler(move |event: OriginalSyncRoomMessageEvent, room: Room| {
        let store = handler_store.clone();
        async move {
            if !matches!(room.encryption_state(), EncryptionState::Encrypted) {
                return;
            }
            let Some((body, kind)) = extract_body(&event) else {
                return;
            };
            let sent_at =
                DateTime::<Utc>::from_timestamp_millis(u64::from(event.origin_server_ts.0) as i64)
                    .unwrap_or_else(Utc::now);
            let message = NewMessage {
                tenant_id,
                room_id: room.room_id().as_str(),
                event_id: event.event_id.as_str(),
                sender: event.sender.as_str(),
                sent_at,
                body: &body,
                message_type: kind,
            };
            match store.insert(&message).await {
                Ok(true) => tracing::debug!(event_id = %event.event_id, "归档新消息"),
                Ok(false) => tracing::debug!(event_id = %event.event_id, "消息已归档"),
                Err(error) => tracing::error!(%error, event_id = %event.event_id, "归档消息失败"),
            }
        }
    });

    let mut settings = SyncSettings::default().timeout(config.sync_timeout);
    loop {
        let sync = tokio::select! {
            _ = &mut shutdown => {
                tracing::info!("收到停止信号，归档参与者退出");
                return Ok(());
            }
            result = client.sync_once(settings.clone()) => result,
        };
        match sync {
            Ok(response) => {
                settings = settings.token(response.next_batch);
                join_invited_rooms(&client, &config.inviter_mxid).await;
            }
            Err(error) => {
                tracing::warn!(%error, "同步失败，稍后重试");
                tokio::time::sleep(std::time::Duration::from_secs(5)).await;
            }
        }
    }
}

/// Joins invited rooms that carry encryption, but only when the trusted inviter issued the invite.
/// This keeps arbitrary users from pushing unrelated rooms into the archive.
async fn join_invited_rooms(client: &Client, trusted_inviter: &OwnedUserId) {
    for room in client.invited_rooms() {
        if matches!(room.encryption_state(), EncryptionState::NotEncrypted) {
            continue;
        }
        let trusted = match room.invite_details().await {
            Ok(details) => details
                .inviter
                .is_some_and(|member| member.user_id() == &*trusted_inviter),
            Err(error) => {
                tracing::warn!(%error, room = %room.room_id(), "无法读取邀请详情");
                false
            }
        };
        if !trusted {
            tracing::warn!(room = %room.room_id(), "邀请方不是受信任的同步服务，忽略");
            continue;
        }
        let room_id = room.room_id().to_owned();
        match client.join_room_by_id(&room_id).await {
            Ok(joined) => {
                if matches!(joined.encryption_state(), EncryptionState::NotEncrypted) {
                    tracing::warn!(room = %room_id, "房间未加密，归档参与者退出");
                    if let Err(error) = joined.leave().await {
                        tracing::warn!(%error, room = %room_id, "退出未加密房间失败");
                    }
                } else {
                    tracing::info!(room = %room_id, "归档参与者已加入加密房间");
                }
            }
            Err(error) => tracing::warn!(%error, room = %room_id, "加入房间失败"),
        }
    }
}

/// Extracts the archived text of a message.
fn extract_body(event: &OriginalSyncRoomMessageEvent) -> Option<(String, &'static str)> {
    match &event.content.msgtype {
        MessageType::Text(content) => Some((content.body.clone(), "text")),
        MessageType::Notice(content) => Some((content.body.clone(), "notice")),
        MessageType::Emote(content) => Some((content.body.clone(), "emote")),
        MessageType::Image(content) => Some((content.body.clone(), "image")),
        MessageType::Audio(content) => Some((content.body.clone(), "audio")),
        MessageType::Video(content) => Some((content.body.clone(), "video")),
        MessageType::File(content) => Some((content.body.clone(), "file")),
        _ => None,
    }
}
