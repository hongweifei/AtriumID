//! PostgreSQL storage and retrieval of decrypted messages.

use std::sync::Arc;

use anyhow::{Context, Result};
use chrono::{DateTime, Utc};
use tokio_postgres::{Client, NoTls};
use uuid::Uuid;

/// One decrypted message waiting to be archived.
pub struct NewMessage<'a> {
    pub tenant_id: Uuid,
    pub room_id: &'a str,
    pub event_id: &'a str,
    pub sender: &'a str,
    pub sent_at: DateTime<Utc>,
    pub body: &'a str,
    pub message_type: &'a str,
}

/// One media message whose bytes should be archived, even when download fails.
pub struct NewAttachment<'a> {
    pub tenant_id: Uuid,
    pub room_id: &'a str,
    pub event_id: &'a str,
    pub sender: &'a str,
    pub sent_at: DateTime<Utc>,
    pub message_type: &'a str,
    pub filename: Option<&'a str>,
    pub content_type: Option<&'a str>,
    pub media_url: Option<&'a str>,
    pub size_bytes: i64,
    pub status: &'a str,
    pub error: Option<&'a str>,
    pub content: Option<&'a [u8]>,
}

/// One archived attachment returned to an authorised reader.
pub struct ArchivedAttachment {
    pub tenant_id: Uuid,
    pub event_id: String,
    pub room_id: String,
    pub sender: String,
    pub sent_at: DateTime<Utc>,
    pub message_type: String,
    pub filename: Option<String>,
    pub content_type: Option<String>,
    pub media_url: Option<String>,
    pub size_bytes: i64,
    pub status: String,
    pub error: Option<String>,
    pub content: Option<Vec<u8>>,
}

/// Search parameters of the archive API.
#[derive(Default)]
pub struct SearchFilter {
    pub tenant_id: Uuid,
    pub query: Option<String>,
    pub room_id: Option<String>,
    pub sender: Option<String>,
    pub from: Option<DateTime<Utc>>,
    pub to: Option<DateTime<Utc>>,
    pub limit: i64,
}

/// One archived message returned to an authorised reader.
#[derive(serde::Serialize)]
pub struct ArchiveHit {
    pub event_id: String,
    pub room_id: String,
    pub sender: String,
    pub sent_at: DateTime<Utc>,
    pub body: String,
    pub message_type: String,
}

/// Connection wrapper around the archive table.
#[derive(Clone)]
pub struct ArchiveStore {
    client: Arc<Client>,
}

impl ArchiveStore {
    /// Connects to PostgreSQL and drives the connection in the background.
    pub async fn connect(dsn: &str) -> Result<Self> {
        let (client, connection) = tokio_postgres::connect(dsn, NoTls)
            .await
            .context("无法连接归档数据库")?;
        tokio::spawn(async move {
            if let Err(error) = connection.await {
                tracing::error!(%error, "归档数据库连接中断");
            }
        });
        Ok(Self {
            client: Arc::new(client),
        })
    }

    /// Inserts a message once; a duplicate event identifier is ignored.
    pub async fn insert(&self, message: &NewMessage<'_>) -> Result<bool> {
        let affected = self
            .client
            .execute(
                "INSERT INTO archive_message
                     (tenant_id, room_id, event_id, sender, sent_at, body, message_type, received_at)
                 VALUES ($1, $2, $3, $4, $5, $6, $7, now())
                 ON CONFLICT (event_id) DO NOTHING",
                &[
                    &message.tenant_id,
                    &message.room_id,
                    &message.event_id,
                    &message.sender,
                    &message.sent_at,
                    &message.body,
                    &message.message_type,
                ],
            )
            .await
            .context("写入归档消息失败")?;
        Ok(affected == 1)
    }

    /// Inserts attachment metadata and bytes once; a duplicate event identifier is ignored.
    pub async fn insert_attachment(&self, attachment: &NewAttachment<'_>) -> Result<bool> {
        let affected = self
            .client
            .execute(
                "INSERT INTO archive_attachment
                     (tenant_id, room_id, event_id, sender, sent_at, message_type,
                      filename, content_type, media_url, size_bytes, status, error, content, received_at)
                 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, now())
                 ON CONFLICT (event_id) DO NOTHING",
                &[
                    &attachment.tenant_id,
                    &attachment.room_id,
                    &attachment.event_id,
                    &attachment.sender,
                    &attachment.sent_at,
                    &attachment.message_type,
                    &attachment.filename,
                    &attachment.content_type,
                    &attachment.media_url,
                    &attachment.size_bytes,
                    &attachment.status,
                    &attachment.error,
                    &attachment.content,
                ],
            )
            .await
            .context("写入归档附件失败")?;
        Ok(affected == 1)
    }

    /// Reads one attachment of one tenant. The tenant predicate keeps retrieval isolated.
    pub async fn attachment(
        &self,
        tenant_id: Uuid,
        event_id: &str,
    ) -> Result<Option<ArchivedAttachment>> {
        let row = self
            .client
            .query_opt(
                "SELECT tenant_id, event_id, room_id, sender, sent_at, message_type,
                        filename, content_type, media_url, size_bytes, status, error, content
                   FROM archive_attachment
                  WHERE tenant_id = $1 AND event_id = $2",
                &[&tenant_id, &event_id],
            )
            .await
            .context("读取归档附件失败")?;
        Ok(row.map(|row| ArchivedAttachment {
            tenant_id: row.get(0),
            event_id: row.get(1),
            room_id: row.get(2),
            sender: row.get(3),
            sent_at: row.get(4),
            message_type: row.get(5),
            filename: row.get(6),
            content_type: row.get(7),
            media_url: row.get(8),
            size_bytes: row.get(9),
            status: row.get(10),
            error: row.get(11),
            content: row.get(12),
        }))
    }

    /// Searches the archive of one tenant with the generated full-text vector, keeping a
    /// literal substring fallback for languages the simple tokenizer does not split.
    pub async fn search(&self, filter: &SearchFilter) -> Result<Vec<ArchiveHit>> {
        let query = normalise_query(filter.query.as_deref());
        let pattern = query
            .as_deref()
            .map(|value| format!("%{}%", escape_like(value)));
        let limit = filter.limit.clamp(1, 500);
        let rows = self
            .client
            .query(
                "SELECT event_id, room_id, sender, sent_at, body, message_type
                   FROM archive_message
                  WHERE tenant_id = $1
                    AND ($2::text IS NULL OR search_vector @@ websearch_to_tsquery('simple', $2)
                         OR body ILIKE $3 ESCAPE '\\')
                    AND ($4::text IS NULL OR room_id = $4)
                    AND ($5::text IS NULL OR sender = $5)
                    AND ($6::timestamptz IS NULL OR sent_at >= $6)
                    AND ($7::timestamptz IS NULL OR sent_at <= $7)
                  ORDER BY sent_at DESC
                  LIMIT $8",
                &[
                    &filter.tenant_id,
                    &query,
                    &pattern,
                    &filter.room_id,
                    &filter.sender,
                    &filter.from,
                    &filter.to,
                    &limit,
                ],
            )
            .await
            .context("检索归档消息失败")?;
        Ok(rows
            .into_iter()
            .map(|row| ArchiveHit {
                event_id: row.get(0),
                room_id: row.get(1),
                sender: row.get(2),
                sent_at: row.get(3),
                body: row.get(4),
                message_type: row.get(5),
            })
            .collect())
    }

    /// Exposes the underlying client to tests that prepare fixtures.
    #[cfg(test)]
    pub(crate) fn client(&self) -> &Client {
        &self.client
    }

    /// Resolves the tenant identifier from its slug.
    pub async fn tenant_id(&self, slug: &str) -> Result<Uuid> {
        let row = self
            .client
            .query_opt("SELECT id FROM app_tenant WHERE slug = $1", &[&slug])
            .await
            .context("查询租户失败")?;
        let Some(row) = row else {
            anyhow::bail!("租户 {slug} 不存在，请先创建租户");
        };
        Ok(row.get(0))
    }

    /// Counts the archived messages of a tenant.
    pub async fn count(&self, tenant_id: Uuid) -> Result<i64> {
        let row = self
            .client
            .query_one(
                "SELECT count(*) FROM archive_message WHERE tenant_id = $1",
                &[&tenant_id],
            )
            .await
            .context("统计归档消息失败")?;
        Ok(row.get(0))
    }
}

/// Collapses a blank search term into no filter, which keeps empty queries cheap and safe.
pub fn normalise_query(value: Option<&str>) -> Option<String> {
    value
        .map(str::trim)
        .filter(|value| !value.is_empty())
        .map(ToOwned::to_owned)
}

/// Escapes LIKE metacharacters so that a search term matches literally.
pub fn escape_like(value: &str) -> String {
    let mut out = String::with_capacity(value.len());
    for ch in value.chars() {
        match ch {
            '\\' | '%' | '_' => {
                out.push('\\');
                out.push(ch);
            }
            _ => out.push(ch),
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::{escape_like, normalise_query};

    #[test]
    fn escapes_like_metacharacters() {
        assert_eq!(escape_like("50%_done"), "50\\%\\_done");
        assert_eq!(escape_like("plain 中文"), "plain 中文");
        assert_eq!(escape_like("back\\slash"), "back\\\\slash");
    }

    #[test]
    fn blank_queries_do_not_filter() {
        assert_eq!(normalise_query(None), None);
        assert_eq!(normalise_query(Some("   ")), None);
        assert_eq!(normalise_query(Some(" 预算 ")), Some("预算".to_string()));
    }
}

#[cfg(test)]
mod integration_tests {
    use chrono::Utc;
    use uuid::Uuid;

    use super::{ArchiveStore, NewAttachment, NewMessage, SearchFilter};

    #[tokio::test]
    async fn archives_and_searches_within_one_tenant() {
        let Ok(dsn) = std::env::var("ATRIUM_ARCHIVER_TEST_DATABASE_URL") else {
            return;
        };
        let store = ArchiveStore::connect(&dsn).await.expect("归档存储连接失败");
        let admin = store.client();

        let tenant = Uuid::new_v4();
        let other_tenant = Uuid::new_v4();
        let tenant_slug = format!("archive-{tenant}");
        admin
            .execute(
                "INSERT INTO app_tenant (id, slug, name, status, created_at, updated_at)
                 VALUES ($1, $2, '归档测试', 'active', now(), now())",
                &[&tenant, &tenant_slug],
            )
            .await
            .expect("插入租户失败");
        assert_eq!(
            store.tenant_id(&tenant_slug).await.expect("租户解析失败"),
            tenant
        );
        admin
            .execute(
                "INSERT INTO app_tenant (id, slug, name, status, created_at, updated_at)
                 VALUES ($1, $2, '归档测试二', 'active', now(), now())",
                &[&other_tenant, &format!("archive-{other_tenant}")],
            )
            .await
            .expect("插入第二租户失败");

        let sent_at = Utc::now();
        let first_event = format!("$event-{}", Uuid::new_v4());
        let second_event = format!("$event-{}", Uuid::new_v4());
        let third_event = format!("$event-{}", Uuid::new_v4());
        let message = NewMessage {
            tenant_id: tenant,
            room_id: "!room:matrix.test",
            event_id: &first_event,
            sender: "@alice:matrix.test",
            sent_at,
            body: "预算 50%_done",
            message_type: "text",
        };
        assert!(store.insert(&message).await.expect("写入失败"));
        assert!(!store.insert(&message).await.expect("重复写入失败"));
        let other = NewMessage {
            tenant_id: other_tenant,
            event_id: &second_event,
            body: "预算 其他租户",
            ..NewMessage {
                tenant_id: other_tenant,
                room_id: "!room:matrix.test",
                event_id: &second_event,
                sender: "@bob:matrix.test",
                sent_at,
                body: "预算 其他租户",
                message_type: "text",
            }
        };
        assert!(store.insert(&other).await.expect("第二租户写入失败"));
        let plain = NewMessage {
            tenant_id: tenant,
            room_id: "!room:matrix.test",
            event_id: &third_event,
            sender: "@alice:matrix.test",
            sent_at,
            body: "没有特殊字符",
            message_type: "text",
        };
        assert!(store.insert(&plain).await.expect("第三条写入失败"));

        let filter = SearchFilter {
            tenant_id: tenant,
            query: Some("预算".to_string()),
            limit: 20,
            ..SearchFilter::default()
        };
        let hits = store.search(&filter).await.expect("检索失败");
        assert_eq!(hits.len(), 1, "跨租户结果泄漏");
        assert_eq!(hits[0].event_id, first_event);

        let literal = SearchFilter {
            tenant_id: tenant,
            query: Some("50%_done".to_string()),
            limit: 20,
            ..SearchFilter::default()
        };
        assert_eq!(store.search(&literal).await.expect("检索失败").len(), 1);

        let wildcard = SearchFilter {
            tenant_id: tenant,
            query: Some("%".to_string()),
            limit: 20,
            ..SearchFilter::default()
        };
        let wildcard_hits = store.search(&wildcard).await.expect("检索失败");
        assert_eq!(wildcard_hits.len(), 1, "通配符未被转义");
        assert_eq!(wildcard_hits[0].event_id, first_event);

        admin
            .execute(
                "DELETE FROM app_tenant WHERE id = ANY($1)",
                &[&vec![tenant, other_tenant]],
            )
            .await
            .expect("清理失败");
    }

    #[tokio::test]
    async fn archives_attachments_within_one_tenant() {
        let Ok(dsn) = std::env::var("ATRIUM_ARCHIVER_TEST_DATABASE_URL") else {
            return;
        };
        let store = ArchiveStore::connect(&dsn).await.expect("归档存储连接失败");
        let admin = store.client();
        let tenant = Uuid::new_v4();
        let other_tenant = Uuid::new_v4();
        for id in [tenant, other_tenant] {
            admin
                .execute(
                    "INSERT INTO app_tenant (id, slug, name, status, created_at, updated_at)
                     VALUES ($1, $2, '附件测试', 'active', now(), now())",
                    &[&id, &format!("attachment-{id}")],
                )
                .await
                .expect("插入租户失败");
        }
        let event_id = format!("$attachment-{}", Uuid::new_v4());
        let sent_at = Utc::now();
        let bytes: &[u8] = b"decrypted media bytes";
        let attachment = NewAttachment {
            tenant_id: tenant,
            room_id: "!room:matrix.test",
            event_id: &event_id,
            sender: "@alice:matrix.test",
            sent_at,
            message_type: "image",
            filename: Some("photo.png"),
            content_type: Some("image/png"),
            media_url: Some("mxc://matrix.test/photo"),
            size_bytes: bytes.len() as i64,
            status: "stored",
            error: None,
            content: Some(bytes),
        };
        assert!(store
            .insert_attachment(&attachment)
            .await
            .expect("写入附件失败"));
        assert!(!store
            .insert_attachment(&attachment)
            .await
            .expect("重复写入附件失败"));

        let stored = store
            .attachment(tenant, &event_id)
            .await
            .expect("读取附件失败")
            .expect("附件不存在");
        assert_eq!(stored.status, "stored");
        assert_eq!(stored.filename.as_deref(), Some("photo.png"));
        assert_eq!(stored.content_type.as_deref(), Some("image/png"));
        assert_eq!(stored.content.as_deref(), Some(bytes));
        assert!(
            store
                .attachment(other_tenant, &event_id)
                .await
                .expect("跨租户读取失败")
                .is_none(),
            "跨租户附件泄漏"
        );

        let failed_event = format!("$attachment-{}", Uuid::new_v4());
        let failed = NewAttachment {
            tenant_id: tenant,
            room_id: "!room:matrix.test",
            event_id: &failed_event,
            sender: "@alice:matrix.test",
            sent_at,
            message_type: "file",
            filename: None,
            content_type: None,
            media_url: Some("mxc://matrix.test/broken"),
            size_bytes: 0,
            status: "failed",
            error: Some("download failed"),
            content: None,
        };
        assert!(store
            .insert_attachment(&failed)
            .await
            .expect("写入失败附件失败"));
        let stored_failed = store
            .attachment(tenant, &failed_event)
            .await
            .expect("读取失败附件失败")
            .expect("失败附件不存在");
        assert_eq!(stored_failed.status, "failed");
        assert_eq!(stored_failed.error.as_deref(), Some("download failed"));
        assert!(stored_failed.content.is_none());

        admin
            .execute(
                "DELETE FROM app_tenant WHERE id = ANY($1)",
                &[&vec![tenant, other_tenant]],
            )
            .await
            .expect("清理失败");
    }
}
