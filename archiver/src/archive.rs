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

    /// Searches the archive of one tenant.
    pub async fn search(&self, filter: &SearchFilter) -> Result<Vec<ArchiveHit>> {
        let pattern = filter
            .query
            .as_deref()
            .map(|query| format!("%{}%", escape_like(query)));
        let limit = filter.limit.clamp(1, 500);
        let rows = self
            .client
            .query(
                "SELECT event_id, room_id, sender, sent_at, body, message_type
                   FROM archive_message
                  WHERE tenant_id = $1
                    AND ($2::text IS NULL OR body ILIKE $2 ESCAPE '\\')
                    AND ($3::text IS NULL OR room_id = $3)
                    AND ($4::text IS NULL OR sender = $4)
                    AND ($5::timestamptz IS NULL OR sent_at >= $5)
                    AND ($6::timestamptz IS NULL OR sent_at <= $6)
                  ORDER BY sent_at DESC
                  LIMIT $7",
                &[
                    &filter.tenant_id,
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
    use super::escape_like;

    #[test]
    fn escapes_like_metacharacters() {
        assert_eq!(escape_like("50%_done"), "50\\%\\_done");
        assert_eq!(escape_like("plain 中文"), "plain 中文");
        assert_eq!(escape_like("back\\slash"), "back\\\\slash");
    }
}

#[cfg(test)]
mod integration_tests {
    use chrono::Utc;
    use uuid::Uuid;

    use super::{ArchiveStore, NewMessage, SearchFilter};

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
}
