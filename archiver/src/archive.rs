//! PostgreSQL 与 libSQL/SQLite 归档存储及检索。
//!
//! 两种后端共用同一套逻辑结构定义与查询文本；libSQL 执行前由
//! [`translate_libsql_sql`] 改写位置参数并翻译必要的 PostgreSQL 语法。
//! libSQL 的 uuid 使用规范小写文本，时间使用协调世界时微秒固定格式文本。

use std::{sync::Arc, time::Duration};

use anyhow::{bail, Context, Result};
use chrono::{DateTime, SecondsFormat, Utc};
use libsql::{Builder as LibSqlBuilder, Connection as LibSqlConnection, Value as LibSqlValue};
use tokio_postgres::{Client, NoTls};
use url::Url;
use uuid::Uuid;

/// 归档消息插入语句，重复事件标识直接忽略。
const INSERT_MESSAGE_SQL: &str = "INSERT INTO archive_message
     (tenant_id, room_id, event_id, sender, sent_at, body, message_type, received_at)
 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
 ON CONFLICT (event_id) DO NOTHING";

/// 归档附件插入语句，重复事件标识直接忽略。
const INSERT_ATTACHMENT_SQL: &str = "INSERT INTO archive_attachment
     (tenant_id, room_id, event_id, sender, sent_at, message_type,
      filename, content_type, media_url, size_bytes, status, error, content, received_at)
 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
 ON CONFLICT (event_id) DO NOTHING";

/// 按租户与事件标识读取单个附件的查询。
const SELECT_ATTACHMENT_SQL: &str =
    "SELECT tenant_id, event_id, room_id, sender, sent_at, message_type,
        filename, content_type, media_url, size_bytes, status, error, content
   FROM archive_attachment
  WHERE tenant_id = $1 AND event_id = $2";

/// 按 slug 解析租户标识的查询。
const SELECT_TENANT_SQL: &str = "SELECT id FROM app_tenant WHERE slug = $1";

/// 统计单个租户归档消息数量的查询。
const COUNT_MESSAGE_SQL: &str = "SELECT count(*) FROM archive_message WHERE tenant_id = $1";

/// PostgreSQL 检索语句：全文检索并保留正文不区分大小写子串回退。
const POSTGRES_SEARCH_SQL: &str = "SELECT event_id, room_id, sender, sent_at, body, message_type
   FROM archive_message
  WHERE tenant_id = $1
    AND ($2::text IS NULL OR search_vector @@ websearch_to_tsquery('simple', $2)
         OR body ILIKE $3 ESCAPE '\\')
    AND ($4::text IS NULL OR room_id = $4)
    AND ($5::text IS NULL OR sender = $5)
    AND ($6::timestamptz IS NULL OR sent_at >= $6)
    AND ($7::timestamptz IS NULL OR sent_at <= $7)
  ORDER BY sent_at DESC
  LIMIT $8";

/// 允许在 libSQL 上静默移除的 PostgreSQL 类型转换。
const ALLOWED_LIBSQL_CASTS: &[&str] = &[
    "uuid",
    "text",
    "timestamptz",
    "inet",
    "int",
    "integer",
    "bigint",
    "boolean",
    "bool",
    "jsonb",
    "json",
    "bytea",
];

/// 只在 PostgreSQL 上可用、在 libSQL 上必须立即拒绝的函数名称。
const UNSUPPORTED_LIBSQL_FUNCTIONS: &[&str] = &[
    "to_tsvector",
    "websearch_to_tsquery",
    "plainto_tsquery",
    "to_tsquery",
    "to_regclass",
    "pg_advisory_lock",
    "pg_try_advisory_lock",
    "pg_advisory_unlock",
    "pg_advisory_xact_lock",
    "set_config",
    "current_setting",
    "unnest",
    "num_nonnulls",
    "array_agg",
    "string_agg",
    "generate_series",
    "jsonb_build_object",
    "jsonb_array_elements",
    "jsonb_each",
    "now",
];

/// 由数据库地址解析出的归档存储目标。
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) enum DatabaseTarget {
    /// PostgreSQL 原生连接。
    Postgres { url: String },
    /// 远程 Turso/libSQL 连接，访问令牌已经校验非空。
    LibSqlRemote { url: String, auth_token: String },
    /// 本地 libSQL/SQLite 文件连接。
    LibSqlLocal { path: String },
}

impl DatabaseTarget {
    /// 按地址协议识别后端，并在配置阶段校验远程访问令牌与地址格式。
    pub(crate) fn parse(raw_url: &str, auth_token: Option<&str>) -> Result<Self> {
        let raw_url = raw_url.trim();
        if raw_url.is_empty() {
            bail!("数据库地址不能为空");
        }
        if let Some(rest) = raw_url.strip_prefix("file:") {
            let path = file_url_path(rest);
            if path.is_empty() {
                bail!("本地 libSQL 地址缺少文件路径：{raw_url}");
            }
            return Ok(Self::LibSqlLocal { path });
        }
        if is_windows_drive_path(raw_url) || raw_url == ":memory:" {
            return Ok(Self::LibSqlLocal {
                path: raw_url.to_owned(),
            });
        }
        if let Some((scheme, _)) = raw_url.split_once("://") {
            match scheme.to_ascii_lowercase().as_str() {
                "postgres" | "postgresql" => {
                    return Ok(Self::Postgres {
                        url: raw_url.to_owned(),
                    })
                }
                "libsql" => {
                    let parsed = Url::parse(raw_url)
                        .with_context(|| format!("远程 libSQL 地址无效：{raw_url}"))?;
                    if parsed.host_str().is_none_or(str::is_empty) {
                        bail!("远程 libSQL 地址必须包含主机名：{raw_url}");
                    }
                    if parsed.query().is_some() {
                        bail!("远程 libSQL 地址不得携带查询参数，请使用访问令牌配置：{raw_url}");
                    }
                    let token = auth_token.map(str::trim).unwrap_or_default();
                    if token.is_empty() {
                        bail!(
                            "远程 libSQL 地址需要设置环境变量 ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN"
                        );
                    }
                    return Ok(Self::LibSqlRemote {
                        url: raw_url.to_owned(),
                        auth_token: token.to_owned(),
                    });
                }
                other => bail!("不支持的数据库地址协议：{other}"),
            }
        }
        if let Some(index) = raw_url.find(':') {
            let prefix = &raw_url[..index];
            if index > 0 && is_url_scheme(prefix) {
                bail!("不支持的数据库地址协议：{prefix}");
            }
        }
        Ok(Self::LibSqlLocal {
            path: raw_url.to_owned(),
        })
    }
}

fn is_windows_drive_path(value: &str) -> bool {
    let bytes = value.as_bytes();
    bytes.len() >= 3
        && bytes[0].is_ascii_alphabetic()
        && bytes[1] == b':'
        && matches!(bytes[2], b'\\' | b'/')
}

fn is_url_scheme(value: &str) -> bool {
    let mut chars = value.chars();
    let Some(first) = chars.next() else {
        return false;
    };
    if !first.is_ascii_alphabetic() {
        return false;
    }
    chars.all(|ch| ch.is_ascii_alphanumeric() || matches!(ch, '+' | '-' | '.'))
}

/// 从 `file:` 之后的片段提取本地文件路径，丢弃查询参数与片段并还原盘符路径。
fn file_url_path(rest: &str) -> String {
    let without_suffix = rest.split(['?', '#']).next().unwrap_or(rest);
    let path = if let Some(after_slashes) = without_suffix.strip_prefix("//") {
        match after_slashes.find('/') {
            Some(index) => &after_slashes[index..],
            None => "",
        }
    } else {
        without_suffix
    };
    let path = if path.is_empty() {
        without_suffix
    } else {
        path
    };
    let bytes = path.as_bytes();
    if bytes.len() > 2 && bytes[0] == b'/' && bytes[1].is_ascii_alphabetic() && bytes[2] == b':' {
        path[1..].to_owned()
    } else {
        path.to_owned()
    }
}

/// 一条待归档的解密消息。
pub struct NewMessage<'a> {
    pub tenant_id: Uuid,
    pub room_id: &'a str,
    pub event_id: &'a str,
    pub sender: &'a str,
    pub sent_at: DateTime<Utc>,
    pub body: &'a str,
    pub message_type: &'a str,
}

/// 一条需要归档字节内容的媒体消息，即使下载失败也需要记录。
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

/// 返回给已授权读取方的归档附件。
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

/// 归档接口的检索参数。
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

/// 返回给已授权读取方的归档消息。
#[derive(serde::Serialize)]
pub struct ArchiveHit {
    pub event_id: String,
    pub room_id: String,
    pub sender: String,
    pub sent_at: DateTime<Utc>,
    pub body: String,
    pub message_type: String,
}

/// 与具体数据库驱动无关的参数值，按目标后端转换为原生或文本参数。
enum SqlParam<'a> {
    Uuid(Option<&'a Uuid>),
    Text(Option<&'a str>),
    Timestamp(Option<&'a DateTime<Utc>>),
    Int64(Option<i64>),
    Bytes(Option<&'a [u8]>),
}

impl SqlParam<'_> {
    /// 转换为 PostgreSQL 驱动可绑定的参数引用，不复制数据。
    fn as_postgres(&self) -> &(dyn tokio_postgres::types::ToSql + Sync) {
        match self {
            Self::Uuid(value) => value,
            Self::Text(value) => value,
            Self::Timestamp(value) => value,
            Self::Int64(value) => value,
            Self::Bytes(value) => value,
        }
    }

    /// 转换为 libSQL 参数值；uuid 与时间使用规范文本，避免依赖数据库端类型转换。
    fn to_libsql(&self) -> LibSqlValue {
        match self {
            Self::Uuid(Some(value)) => LibSqlValue::Text(value.to_string()),
            Self::Uuid(None) => LibSqlValue::Null,
            Self::Text(Some(value)) => LibSqlValue::Text((*value).to_owned()),
            Self::Text(None) => LibSqlValue::Null,
            Self::Timestamp(Some(value)) => LibSqlValue::Text(format_timestamp(**value)),
            Self::Timestamp(None) => LibSqlValue::Null,
            Self::Int64(Some(value)) => LibSqlValue::Integer(*value),
            Self::Int64(None) => LibSqlValue::Null,
            Self::Bytes(Some(value)) => LibSqlValue::Blob(value.to_vec()),
            Self::Bytes(None) => LibSqlValue::Null,
        }
    }
}

enum Backend {
    Postgres(Arc<Client>),
    LibSql(Arc<LibSqlConnection>),
}

/// 归档表的连接封装，支持 PostgreSQL 与 libSQL/SQLite。
#[derive(Clone)]
pub struct ArchiveStore {
    backend: Arc<Backend>,
}

impl ArchiveStore {
    /// 按数据库地址连接归档存储；远程 libSQL 必须提供非空访问令牌。
    pub async fn connect(database_url: &str, auth_token: Option<&str>) -> Result<Self> {
        match DatabaseTarget::parse(database_url, auth_token)? {
            DatabaseTarget::Postgres { url } => {
                let (client, connection) = tokio_postgres::connect(&url, NoTls)
                    .await
                    .context("无法连接归档数据库")?;
                tokio::spawn(async move {
                    if let Err(error) = connection.await {
                        tracing::error!(%error, "归档数据库连接中断");
                    }
                });
                Ok(Self {
                    backend: Arc::new(Backend::Postgres(Arc::new(client))),
                })
            }
            DatabaseTarget::LibSqlLocal { path } => {
                let database = LibSqlBuilder::new_local(&path)
                    .build()
                    .await
                    .with_context(|| format!("无法打开本地归档数据库 {path}"))?;
                let connection = database
                    .connect()
                    .with_context(|| format!("无法连接本地归档数据库 {path}"))?;
                connection
                    .busy_timeout(Duration::from_secs(5))
                    .context("无法配置本地归档数据库忙等待")?;
                connection
                    .execute_batch("PRAGMA foreign_keys = ON; PRAGMA journal_mode = WAL;")
                    .await
                    .context("无法配置本地归档数据库")?;
                verify_libsql(&connection).await?;
                Ok(Self {
                    backend: Arc::new(Backend::LibSql(Arc::new(connection))),
                })
            }
            DatabaseTarget::LibSqlRemote { url, auth_token } => {
                let database = LibSqlBuilder::new_remote(url.clone(), auth_token)
                    .build()
                    .await
                    .with_context(|| format!("无法创建远程归档数据库连接 {url}"))?;
                let connection = database
                    .connect()
                    .with_context(|| format!("无法连接远程归档数据库 {url}"))?;
                verify_libsql(&connection).await?;
                Ok(Self {
                    backend: Arc::new(Backend::LibSql(Arc::new(connection))),
                })
            }
        }
    }

    /// 插入一条消息；重复事件标识返回 false。
    pub async fn insert(&self, message: &NewMessage<'_>) -> Result<bool> {
        let received_at = Utc::now();
        let params = [
            SqlParam::Uuid(Some(&message.tenant_id)),
            SqlParam::Text(Some(message.room_id)),
            SqlParam::Text(Some(message.event_id)),
            SqlParam::Text(Some(message.sender)),
            SqlParam::Timestamp(Some(&message.sent_at)),
            SqlParam::Text(Some(message.body)),
            SqlParam::Text(Some(message.message_type)),
            SqlParam::Timestamp(Some(&received_at)),
        ];
        let affected = self
            .execute(INSERT_MESSAGE_SQL, &params)
            .await
            .context("写入归档消息失败")?;
        Ok(affected == 1)
    }

    /// 插入一条附件的元数据与字节；重复事件标识返回 false。
    pub async fn insert_attachment(&self, attachment: &NewAttachment<'_>) -> Result<bool> {
        let received_at = Utc::now();
        let params = [
            SqlParam::Uuid(Some(&attachment.tenant_id)),
            SqlParam::Text(Some(attachment.room_id)),
            SqlParam::Text(Some(attachment.event_id)),
            SqlParam::Text(Some(attachment.sender)),
            SqlParam::Timestamp(Some(&attachment.sent_at)),
            SqlParam::Text(Some(attachment.message_type)),
            SqlParam::Text(attachment.filename),
            SqlParam::Text(attachment.content_type),
            SqlParam::Text(attachment.media_url),
            SqlParam::Int64(Some(attachment.size_bytes)),
            SqlParam::Text(Some(attachment.status)),
            SqlParam::Text(attachment.error),
            SqlParam::Bytes(attachment.content),
            SqlParam::Timestamp(Some(&received_at)),
        ];
        let affected = self
            .execute(INSERT_ATTACHMENT_SQL, &params)
            .await
            .context("写入归档附件失败")?;
        Ok(affected == 1)
    }

    /// 读取一个租户的单个附件，租户条件保证跨租户隔离。
    pub async fn attachment(
        &self,
        tenant_id: Uuid,
        event_id: &str,
    ) -> Result<Option<ArchivedAttachment>> {
        let params = [
            SqlParam::Uuid(Some(&tenant_id)),
            SqlParam::Text(Some(event_id)),
        ];
        match self.backend.as_ref() {
            Backend::Postgres(client) => {
                let references = postgres_params(&params);
                let row = client
                    .query_opt(SELECT_ATTACHMENT_SQL, &references)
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
            Backend::LibSql(connection) => {
                let row = libsql_query_opt(connection, SELECT_ATTACHMENT_SQL, &params)
                    .await
                    .context("读取归档附件失败")?;
                let Some(row) = row else {
                    return Ok(None);
                };
                Ok(Some(ArchivedAttachment {
                    tenant_id: libsql_uuid(&row, 0, "tenant_id")?,
                    event_id: libsql_text(&row, 1, "event_id")?,
                    room_id: libsql_text(&row, 2, "room_id")?,
                    sender: libsql_text(&row, 3, "sender")?,
                    sent_at: libsql_timestamp(&row, 4, "sent_at")?,
                    message_type: libsql_text(&row, 5, "message_type")?,
                    filename: libsql_optional_text(&row, 6, "filename")?,
                    content_type: libsql_optional_text(&row, 7, "content_type")?,
                    media_url: libsql_optional_text(&row, 8, "media_url")?,
                    size_bytes: libsql_i64(&row, 9, "size_bytes")?,
                    status: libsql_text(&row, 10, "status")?,
                    error: libsql_optional_text(&row, 11, "error")?,
                    content: libsql_optional_blob(&row, 12, "content")?,
                }))
            }
        }
    }

    /// 按租户检索归档消息。
    ///
    /// PostgreSQL 使用生成列全文检索并保留正文不区分大小写子串回退。
    /// libSQL 没有分词与全文索引，改为把查询按空白切分为小写词元，要求全部词元
    /// 在 `search_vector`（正文的小写生成列）中以字面子串出现，同时保留完整查询
    /// 子串回退。匹配使用 `LIKE ... ESCAPE '\'` 转义通配符；该比较仅对 ASCII
    /// 字符完成大小写折叠，与 libSQL 的 `lower`、`LIKE` 行为一致。
    pub async fn search(&self, filter: &SearchFilter) -> Result<Vec<ArchiveHit>> {
        let query = normalise_query(filter.query.as_deref());
        let limit = filter.limit.clamp(1, 500);
        match self.backend.as_ref() {
            Backend::Postgres(client) => {
                let pattern = query
                    .as_deref()
                    .map(|value| format!("%{}%", escape_like(value)));
                let params = [
                    SqlParam::Uuid(Some(&filter.tenant_id)),
                    SqlParam::Text(query.as_deref()),
                    SqlParam::Text(pattern.as_deref()),
                    SqlParam::Text(filter.room_id.as_deref()),
                    SqlParam::Text(filter.sender.as_deref()),
                    SqlParam::Timestamp(filter.from.as_ref()),
                    SqlParam::Timestamp(filter.to.as_ref()),
                    SqlParam::Int64(Some(limit)),
                ];
                let references = postgres_params(&params);
                let rows = client
                    .query(POSTGRES_SEARCH_SQL, &references)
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
            Backend::LibSql(connection) => {
                let tokens = query
                    .as_deref()
                    .map(libsql_search_tokens)
                    .unwrap_or_default();
                let token_patterns: Vec<String> =
                    tokens.iter().map(|token| format!("%{token}%")).collect();
                let full_pattern = query.as_deref().map(libsql_search_pattern);
                let sql = libsql_search_sql(token_patterns.len());
                let mut params = vec![
                    SqlParam::Uuid(Some(&filter.tenant_id)),
                    SqlParam::Text(query.as_deref()),
                    SqlParam::Text(full_pattern.as_deref()),
                ];
                for pattern in &token_patterns {
                    params.push(SqlParam::Text(Some(pattern.as_str())));
                }
                params.push(SqlParam::Text(filter.room_id.as_deref()));
                params.push(SqlParam::Text(filter.sender.as_deref()));
                params.push(SqlParam::Timestamp(filter.from.as_ref()));
                params.push(SqlParam::Timestamp(filter.to.as_ref()));
                params.push(SqlParam::Int64(Some(limit)));
                let hits = libsql_query(connection, &sql, &params, |row| {
                    Ok(ArchiveHit {
                        event_id: libsql_text(row, 0, "event_id")?,
                        room_id: libsql_text(row, 1, "room_id")?,
                        sender: libsql_text(row, 2, "sender")?,
                        sent_at: libsql_timestamp(row, 3, "sent_at")?,
                        body: libsql_text(row, 4, "body")?,
                        message_type: libsql_text(row, 5, "message_type")?,
                    })
                })
                .await
                .context("检索归档消息失败")?;
                Ok(hits)
            }
        }
    }

    /// 仅供测试读取 PostgreSQL 客户端以准备与清理测试数据。
    #[cfg(test)]
    pub(crate) fn postgres_client(&self) -> &Client {
        match self.backend.as_ref() {
            Backend::Postgres(client) => client,
            Backend::LibSql(_) => panic!("该测试需要 PostgreSQL 后端"),
        }
    }

    /// 按 slug 解析租户标识。
    pub async fn tenant_id(&self, slug: &str) -> Result<Uuid> {
        let params = [SqlParam::Text(Some(slug))];
        match self.backend.as_ref() {
            Backend::Postgres(client) => {
                let references = postgres_params(&params);
                let row = client
                    .query_opt(SELECT_TENANT_SQL, &references)
                    .await
                    .context("查询租户失败")?;
                let Some(row) = row else {
                    bail!("租户 {slug} 不存在，请先创建租户");
                };
                Ok(row.get(0))
            }
            Backend::LibSql(connection) => {
                let row = libsql_query_opt(connection, SELECT_TENANT_SQL, &params)
                    .await
                    .context("查询租户失败")?;
                let Some(row) = row else {
                    bail!("租户 {slug} 不存在，请先创建租户");
                };
                libsql_uuid(&row, 0, "id")
            }
        }
    }

    /// 统计单个租户的归档消息数量。
    pub async fn count(&self, tenant_id: Uuid) -> Result<i64> {
        let params = [SqlParam::Uuid(Some(&tenant_id))];
        match self.backend.as_ref() {
            Backend::Postgres(client) => {
                let references = postgres_params(&params);
                let row = client
                    .query_one(COUNT_MESSAGE_SQL, &references)
                    .await
                    .context("统计归档消息失败")?;
                Ok(row.get(0))
            }
            Backend::LibSql(connection) => {
                let row = libsql_query_one(connection, COUNT_MESSAGE_SQL, &params)
                    .await
                    .context("统计归档消息失败")?;
                libsql_i64(&row, 0, "count")
            }
        }
    }

    /// 在两种后端上执行写入语句并返回影响行数。
    async fn execute(&self, sql: &str, params: &[SqlParam<'_>]) -> Result<u64> {
        match self.backend.as_ref() {
            Backend::Postgres(client) => {
                let references = postgres_params(params);
                client
                    .execute(sql, &references)
                    .await
                    .map_err(anyhow::Error::from)
            }
            Backend::LibSql(connection) => libsql_execute(connection, sql, params).await,
        }
    }
}

fn postgres_params<'a>(
    params: &'a [SqlParam<'a>],
) -> Vec<&'a (dyn tokio_postgres::types::ToSql + Sync)> {
    params.iter().map(SqlParam::as_postgres).collect()
}

async fn verify_libsql(connection: &LibSqlConnection) -> Result<()> {
    let mut rows = connection
        .query("SELECT 1", ())
        .await
        .context("无法连接归档数据库")?;
    rows.next()
        .await
        .context("无法连接归档数据库")?
        .context("无法连接归档数据库")?;
    Ok(())
}

fn format_timestamp(value: DateTime<Utc>) -> String {
    value.to_rfc3339_opts(SecondsFormat::Micros, true)
}

fn parse_timestamp(raw: &str) -> Result<DateTime<Utc>> {
    Ok(DateTime::parse_from_rfc3339(raw)
        .with_context(|| format!("时间值不是 RFC3339 格式：{raw}"))?
        .with_timezone(&Utc))
}

/// 将前端提交的查询整理为无首尾空白的形式；空白查询视为不过滤。
pub fn normalise_query(value: Option<&str>) -> Option<String> {
    value
        .map(str::trim)
        .filter(|value| !value.is_empty())
        .map(ToOwned::to_owned)
}

/// 转义 LIKE 通配符，使检索词按字面匹配。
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

/// libSQL 检索词切分：按空白分词、按 ASCII 小写折叠并转义 LIKE 通配符。
pub fn libsql_search_tokens(query: &str) -> Vec<String> {
    query
        .split_whitespace()
        .map(|token| escape_like(&token.to_ascii_lowercase()))
        .filter(|token| !token.is_empty())
        .collect()
}

/// libSQL 完整查询子串匹配模式，使用小写折叠后的字面值。
pub fn libsql_search_pattern(query: &str) -> String {
    format!("%{}%", escape_like(&query.to_ascii_lowercase()))
}

/// 构造 libSQL 检索语句；词元数量决定参数位置，过滤条件与排序保持与 PostgreSQL 一致。
fn libsql_search_sql(token_count: usize) -> String {
    let mut sql = String::from(
        "SELECT event_id, room_id, sender, sent_at, body, message_type
   FROM archive_message
  WHERE tenant_id = $1
    AND ($2 IS NULL OR search_vector LIKE $3 ESCAPE '\\'",
    );
    let mut next = 4;
    if token_count > 0 {
        sql.push_str(" OR (");
        for index in 0..token_count {
            if index > 0 {
                sql.push_str(" AND ");
            }
            sql.push_str(&format!("search_vector LIKE ${next} ESCAPE '\\'"));
            next += 1;
        }
        sql.push(')');
    }
    let room = next;
    let sender = next + 1;
    let from = next + 2;
    let to = next + 3;
    let limit = next + 4;
    sql.push_str(&format!(
        ")
    AND (${room} IS NULL OR room_id = ${room})
    AND (${sender} IS NULL OR sender = ${sender})
    AND (${from} IS NULL OR sent_at >= ${from})
    AND (${to} IS NULL OR sent_at <= ${to})
  ORDER BY sent_at DESC
  LIMIT ${limit}"
    ));
    sql
}

/// 改写后的 libSQL 语句与参数引用顺序。
struct TranslatedSql {
    sql: String,
    arg_order: Vec<usize>,
}

/// 将 PostgreSQL 风格的位置参数与允许的语法翻译为 libSQL 可用语句。
///
/// 支持 `$n` 占位符改写为 `?` 并按出现顺序重排参数、移除白名单内的类型转换、
/// 把 `ILIKE` 改写为 `LIKE`。对全文检索运算符、PostgreSQL 专用函数、不支持的
/// 类型转换与锁子句立即返回错误，不静默丢弃。
fn translate_libsql_sql(sql: &str) -> Result<TranslatedSql> {
    let bytes = sql.as_bytes();
    let mut out = String::with_capacity(sql.len() + 16);
    let mut arg_order = Vec::new();
    let mut index = 0;
    while index < bytes.len() {
        let byte = bytes[index];
        match byte {
            b'\'' => {
                index = copy_single_quoted(sql, index, &mut out)?;
            }
            b'"' | b'`' => {
                index = copy_quoted(sql, index, &mut out, byte)?;
            }
            b'[' => {
                index = copy_bracket_identifier(sql, index, &mut out)?;
            }
            b'-' if index + 1 < bytes.len() && bytes[index + 1] == b'-' => {
                let end = sql[index..]
                    .find('\n')
                    .map(|offset| index + offset + 1)
                    .unwrap_or(sql.len());
                out.push_str(&sql[index..end]);
                index = end;
            }
            b'/' if index + 1 < bytes.len() && bytes[index + 1] == b'*' => {
                let Some(offset) = sql[index + 2..].find("*/") else {
                    bail!("libSQL 语句包含未闭合的块注释");
                };
                let end = index + offset + 4;
                out.push_str(&sql[index..end]);
                index = end;
            }
            b':' if index + 1 < bytes.len() && bytes[index + 1] == b':' => {
                let mut cursor = index + 2;
                while cursor < bytes.len() && bytes[cursor].is_ascii_whitespace() {
                    cursor += 1;
                }
                let start = cursor;
                while cursor < bytes.len() && is_identifier_part(bytes[cursor]) {
                    cursor += 1;
                }
                if cursor == start {
                    bail!("libSQL 无法识别类型转换写法");
                }
                let cast = sql[start..cursor].to_ascii_lowercase();
                if !ALLOWED_LIBSQL_CASTS.contains(&cast.as_str()) {
                    bail!("libSQL 不支持 PostgreSQL 类型转换 ::{cast}");
                }
                index = cursor;
            }
            b'@' if index + 1 < bytes.len() && bytes[index + 1] == b'@' => {
                bail!("libSQL 不支持 PostgreSQL 全文检索运算符 @@");
            }
            b'$' => {
                if index + 1 < bytes.len() && bytes[index + 1].is_ascii_digit() {
                    let mut cursor = index + 1;
                    while cursor < bytes.len() && bytes[cursor].is_ascii_digit() {
                        cursor += 1;
                    }
                    let number: usize = sql[index + 1..cursor]
                        .parse()
                        .with_context(|| format!("无效的 SQL 参数编号：{}", &sql[index..cursor]))?;
                    if number == 0 {
                        bail!("SQL 参数编号必须从 $1 开始");
                    }
                    arg_order.push(number - 1);
                    out.push('?');
                    index = cursor;
                } else if index + 1 < bytes.len()
                    && (bytes[index + 1] == b'$' || is_identifier_start(bytes[index + 1]))
                {
                    bail!("libSQL 不支持 PostgreSQL 美元引用字符串");
                } else {
                    out.push('$');
                    index += 1;
                }
            }
            _ if is_identifier_start(byte) => {
                let mut end = index + 1;
                while end < bytes.len() && is_identifier_part(bytes[end]) {
                    end += 1;
                }
                let word = &sql[index..end];
                let lower = word.to_ascii_lowercase();
                let followed_by_call = next_non_space_byte(bytes, end) == Some(b'(');
                if UNSUPPORTED_LIBSQL_FUNCTIONS.contains(&lower.as_str()) && followed_by_call {
                    bail!("libSQL 不支持 PostgreSQL 函数或表达式 {word}(...)");
                }
                if matches!(lower.as_str(), "any" | "all" | "array") && followed_by_call {
                    bail!("libSQL 不支持 PostgreSQL 表达式 {word}(...)");
                }
                match lower.as_str() {
                    "ilike" => out.push_str("LIKE"),
                    "for" => {
                        let next = next_word(sql, bytes, end);
                        if matches!(
                            next.to_ascii_lowercase().as_str(),
                            "update" | "share" | "no" | "key"
                        ) {
                            bail!("libSQL 不支持锁子句 FOR {next}");
                        }
                        out.push_str(word);
                    }
                    "distinct" => {
                        let next = next_word(sql, bytes, end);
                        if next.eq_ignore_ascii_case("on") {
                            bail!("libSQL 不支持子句 DISTINCT ON");
                        }
                        out.push_str(word);
                    }
                    "skip" => {
                        let next = next_word(sql, bytes, end);
                        if next.eq_ignore_ascii_case("locked") {
                            bail!("libSQL 不支持子句 SKIP LOCKED");
                        }
                        out.push_str(word);
                    }
                    _ => out.push_str(word),
                }
                index = end;
            }
            _ => {
                let ch = sql[index..].chars().next().expect("索引位于字符边界");
                out.push(ch);
                index += ch.len_utf8();
            }
        }
    }
    Ok(TranslatedSql {
        sql: out,
        arg_order,
    })
}

fn is_identifier_start(byte: u8) -> bool {
    byte.is_ascii_alphabetic() || byte == b'_'
}

fn is_identifier_part(byte: u8) -> bool {
    is_identifier_start(byte) || byte.is_ascii_digit()
}

fn next_non_space_byte(bytes: &[u8], mut index: usize) -> Option<u8> {
    while index < bytes.len() && bytes[index].is_ascii_whitespace() {
        index += 1;
    }
    bytes.get(index).copied()
}

fn next_word<'a>(sql: &'a str, bytes: &[u8], mut index: usize) -> &'a str {
    while index < bytes.len() && bytes[index].is_ascii_whitespace() {
        index += 1;
    }
    let start = index;
    while index < bytes.len() && is_identifier_part(bytes[index]) {
        index += 1;
    }
    &sql[start..index]
}

fn copy_single_quoted(sql: &str, start: usize, out: &mut String) -> Result<usize> {
    let bytes = sql.as_bytes();
    let mut index = start + 1;
    while index < bytes.len() {
        if bytes[index] == b'\'' {
            if index + 1 < bytes.len() && bytes[index + 1] == b'\'' {
                index += 2;
                continue;
            }
            index += 1;
            out.push_str(&sql[start..index]);
            return Ok(index);
        }
        index += 1;
    }
    bail!("libSQL 语句包含未闭合的字符串字面量")
}

fn copy_quoted(sql: &str, start: usize, out: &mut String, quote: u8) -> Result<usize> {
    let bytes = sql.as_bytes();
    let mut index = start + 1;
    while index < bytes.len() {
        if bytes[index] == quote {
            if index + 1 < bytes.len() && bytes[index + 1] == quote {
                index += 2;
                continue;
            }
            index += 1;
            out.push_str(&sql[start..index]);
            return Ok(index);
        }
        index += 1;
    }
    bail!("libSQL 语句包含未闭合的标识符引号")
}

fn copy_bracket_identifier(sql: &str, start: usize, out: &mut String) -> Result<usize> {
    let bytes = sql.as_bytes();
    let mut index = start + 1;
    while index < bytes.len() {
        if bytes[index] == b']' {
            index += 1;
            out.push_str(&sql[start..index]);
            return Ok(index);
        }
        index += 1;
    }
    bail!("libSQL 语句包含未闭合的方括号标识符")
}

fn libsql_bound_values(
    params: &[SqlParam<'_>],
    arg_order: &[usize],
) -> Result<Vec<Result<LibSqlValue, libsql::Error>>> {
    let mut values = Vec::with_capacity(arg_order.len());
    for &position in arg_order {
        let Some(param) = params.get(position) else {
            bail!("SQL 缺少参数 ${}", position + 1);
        };
        values.push(Ok(param.to_libsql()));
    }
    Ok(values)
}

async fn libsql_execute(
    connection: &LibSqlConnection,
    sql: &str,
    params: &[SqlParam<'_>],
) -> Result<u64> {
    let translated = translate_libsql_sql(sql)?;
    let values = libsql_bound_values(params, &translated.arg_order)?;
    connection
        .execute(&translated.sql, libsql::params_from_iter(values))
        .await
        .map_err(anyhow::Error::from)
}

async fn libsql_query<T, F>(
    connection: &LibSqlConnection,
    sql: &str,
    params: &[SqlParam<'_>],
    mut map: F,
) -> Result<Vec<T>>
where
    F: FnMut(&libsql::Row) -> Result<T>,
{
    let translated = translate_libsql_sql(sql)?;
    let values = libsql_bound_values(params, &translated.arg_order)?;
    let mut rows = connection
        .query(&translated.sql, libsql::params_from_iter(values))
        .await?;
    let mut collected = Vec::new();
    // 本地驱动返回的行指向同一语句游标，必须在推进到下一行前完成取值。
    while let Some(row) = rows.next().await? {
        collected.push(map(&row)?);
    }
    Ok(collected)
}

async fn libsql_query_opt(
    connection: &LibSqlConnection,
    sql: &str,
    params: &[SqlParam<'_>],
) -> Result<Option<libsql::Row>> {
    let translated = translate_libsql_sql(sql)?;
    let values = libsql_bound_values(params, &translated.arg_order)?;
    let mut rows = connection
        .query(&translated.sql, libsql::params_from_iter(values))
        .await?;
    rows.next().await.map_err(anyhow::Error::from)
}

async fn libsql_query_one(
    connection: &LibSqlConnection,
    sql: &str,
    params: &[SqlParam<'_>],
) -> Result<libsql::Row> {
    let translated = translate_libsql_sql(sql)?;
    let values = libsql_bound_values(params, &translated.arg_order)?;
    let mut rows = connection
        .query(&translated.sql, libsql::params_from_iter(values))
        .await?;
    let Some(row) = rows.next().await? else {
        bail!("查询未返回预期结果行");
    };
    Ok(row)
}

fn libsql_value(row: &libsql::Row, index: i32, column: &str) -> Result<LibSqlValue> {
    row.get_value(index)
        .with_context(|| format!("读取归档列 {column} 失败"))
}

fn libsql_text(row: &libsql::Row, index: i32, column: &str) -> Result<String> {
    match libsql_value(row, index, column)? {
        LibSqlValue::Text(value) => Ok(value),
        other => bail!(
            "列 {column} 类型错误：期望文本，实际 {}",
            libsql_value_kind(&other)
        ),
    }
}

fn libsql_optional_text(row: &libsql::Row, index: i32, column: &str) -> Result<Option<String>> {
    match libsql_value(row, index, column)? {
        LibSqlValue::Null => Ok(None),
        LibSqlValue::Text(value) => Ok(Some(value)),
        other => bail!(
            "列 {column} 类型错误：期望文本或空值，实际 {}",
            libsql_value_kind(&other)
        ),
    }
}

fn libsql_uuid(row: &libsql::Row, index: i32, column: &str) -> Result<Uuid> {
    let raw = libsql_text(row, index, column)?;
    Uuid::parse_str(&raw).with_context(|| format!("列 {column} 不是合法标识：{raw}"))
}

fn libsql_timestamp(row: &libsql::Row, index: i32, column: &str) -> Result<DateTime<Utc>> {
    let raw = libsql_text(row, index, column)?;
    parse_timestamp(&raw).with_context(|| format!("列 {column} 时间格式无效"))
}

fn libsql_i64(row: &libsql::Row, index: i32, column: &str) -> Result<i64> {
    match libsql_value(row, index, column)? {
        LibSqlValue::Integer(value) => Ok(value),
        other => bail!(
            "列 {column} 类型错误：期望整数，实际 {}",
            libsql_value_kind(&other)
        ),
    }
}

fn libsql_optional_blob(row: &libsql::Row, index: i32, column: &str) -> Result<Option<Vec<u8>>> {
    match libsql_value(row, index, column)? {
        LibSqlValue::Null => Ok(None),
        LibSqlValue::Blob(value) => Ok(Some(value)),
        other => bail!(
            "列 {column} 类型错误：期望二进制数据或空值，实际 {}",
            libsql_value_kind(&other)
        ),
    }
}

fn libsql_value_kind(value: &LibSqlValue) -> &'static str {
    match value {
        LibSqlValue::Null => "空值",
        LibSqlValue::Integer(_) => "整数",
        LibSqlValue::Real(_) => "浮点数",
        LibSqlValue::Text(_) => "文本",
        LibSqlValue::Blob(_) => "二进制数据",
    }
}

#[cfg(test)]
mod tests {
    use super::{
        escape_like, libsql_search_pattern, libsql_search_sql, libsql_search_tokens,
        normalise_query, translate_libsql_sql, DatabaseTarget,
    };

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

    #[test]
    fn classifies_database_urls_and_requires_remote_token() {
        assert_eq!(
            DatabaseTarget::parse("postgres://atrium:pw@127.0.0.1:5432/atrium", None)
                .expect("PostgreSQL 地址应被接受"),
            DatabaseTarget::Postgres {
                url: "postgres://atrium:pw@127.0.0.1:5432/atrium".to_string()
            }
        );
        assert_eq!(
            DatabaseTarget::parse("postgresql://atrium@localhost/atrium", None)
                .expect("postgresql 别名应被接受"),
            DatabaseTarget::Postgres {
                url: "postgresql://atrium@localhost/atrium".to_string()
            }
        );
        let missing = DatabaseTarget::parse("libsql://example.turso.io", None)
            .expect_err("缺少令牌必须立即失败");
        assert!(missing
            .to_string()
            .contains("ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN"));
        let blank = DatabaseTarget::parse("libsql://example.turso.io", Some("   "))
            .expect_err("空白令牌必须立即失败");
        assert!(blank
            .to_string()
            .contains("ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN"));
        assert_eq!(
            DatabaseTarget::parse("libsql://example.turso.io", Some(" token "))
                .expect("远程 libSQL 地址应被接受"),
            DatabaseTarget::LibSqlRemote {
                url: "libsql://example.turso.io".to_string(),
                auth_token: "token".to_string(),
            }
        );
        assert!(
            DatabaseTarget::parse("libsql://example.turso.io?auth_token=x", Some("t")).is_err()
        );
        assert!(DatabaseTarget::parse("libsql://example.turso.io?", Some("t")).is_err());
        assert!(DatabaseTarget::parse("libsql://", Some("t")).is_err());
        assert!(DatabaseTarget::parse("mysql://localhost/atrium", None).is_err());
        assert!(DatabaseTarget::parse("", None).is_err());
    }

    #[test]
    fn classifies_local_paths_and_file_urls() {
        assert_eq!(
            DatabaseTarget::parse("file:.tmp/archive.db", None).expect("相对 file 地址应被接受"),
            DatabaseTarget::LibSqlLocal {
                path: ".tmp/archive.db".to_string()
            }
        );
        assert_eq!(
            DatabaseTarget::parse("file:/var/lib/atrium/archive.db", None)
                .expect("绝对 file 地址应被接受"),
            DatabaseTarget::LibSqlLocal {
                path: "/var/lib/atrium/archive.db".to_string()
            }
        );
        assert_eq!(
            DatabaseTarget::parse("file:///C:/atrium/archive.db?mode=rwc", None)
                .expect("Windows file 地址应被接受"),
            DatabaseTarget::LibSqlLocal {
                path: "C:/atrium/archive.db".to_string()
            }
        );
        assert_eq!(
            DatabaseTarget::parse(r"C:\atrium\archive.db", None).expect("Windows 路径应被接受"),
            DatabaseTarget::LibSqlLocal {
                path: r"C:\atrium\archive.db".to_string()
            }
        );
        assert_eq!(
            DatabaseTarget::parse("data/atrium.db", None).expect("相对路径应被接受"),
            DatabaseTarget::LibSqlLocal {
                path: "data/atrium.db".to_string()
            }
        );
        assert_eq!(
            DatabaseTarget::parse(":memory:", None).expect("内存数据库应被接受"),
            DatabaseTarget::LibSqlLocal {
                path: ":memory:".to_string()
            }
        );
        assert!(DatabaseTarget::parse("file:", None).is_err());
    }

    #[test]
    fn libsql_search_tokens_fold_ascii_and_escape_like() {
        assert_eq!(
            libsql_search_tokens("  Budget  50%_done "),
            vec!["budget".to_string(), "50\\%\\_done".to_string()]
        );
        assert_eq!(
            libsql_search_tokens("预算 中文"),
            vec!["预算".to_string(), "中文".to_string()]
        );
        assert_eq!(libsql_search_pattern("A\\B%"), "%a\\\\b\\%%");
        let sql = libsql_search_sql(2);
        assert!(sql.contains("search_vector LIKE $3 ESCAPE '\\'"));
        assert!(
            sql.contains("search_vector LIKE $4 ESCAPE '\\' AND search_vector LIKE $5 ESCAPE '\\'")
        );
        assert!(sql.contains("LIMIT $10"));
    }

    #[test]
    fn translates_placeholders_and_portable_syntax() {
        let translated = translate_libsql_sql(
            "SELECT a FROM t WHERE b ILIKE $2 ESCAPE '\\' AND c = $1::text AND d = $2",
        )
        .expect("可移植语句应翻译成功");
        assert_eq!(
            translated.sql,
            "SELECT a FROM t WHERE b LIKE ? ESCAPE '\\' AND c = ? AND d = ?"
        );
        assert_eq!(translated.arg_order, vec![1, 0, 1]);
    }

    #[test]
    fn rejects_unsupported_postgres_sql() {
        for statement in [
            "SELECT * FROM archive_message WHERE search_vector @@ websearch_to_tsquery('simple', $1)",
            "SELECT * FROM archive_message WHERE to_tsvector('simple', body) IS NOT NULL",
            "SELECT * FROM archive_message WHERE body ILIKE $1 FOR UPDATE",
            "SELECT * FROM archive_message SKIP LOCKED",
            "SELECT DISTINCT ON (room_id) room_id FROM archive_message",
            "SELECT * FROM t WHERE id = ANY($1)",
            "SELECT * FROM t WHERE kind::regclass IS NOT NULL",
            "SELECT * FROM t WHERE id = now()",
            "SELECT * FROM t WHERE id = $0",
        ] {
            assert!(
                translate_libsql_sql(statement).is_err(),
                "不支持语句应失败：{statement}"
            );
        }
    }
}

#[cfg(test)]
mod integration_tests {
    use std::path::Path;

    use chrono::{DateTime, SecondsFormat, Utc};
    use uuid::Uuid;

    use super::{
        libsql_timestamp, ArchiveStore, LibSqlBuilder, NewAttachment, NewMessage, SearchFilter,
    };

    /// 与 schema/libsql.sql 中归档表定义一致的测试结构。
    const LIBSQL_ARCHIVE_SCHEMA: &str = "
CREATE TABLE app_tenant (
    id TEXT PRIMARY KEY,
    slug TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('active', 'suspended', 'archived')),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    brand_name TEXT NOT NULL DEFAULT '',
    brand_color TEXT NOT NULL DEFAULT '',
    logo_data TEXT NOT NULL DEFAULT '',
    support_email TEXT NOT NULL DEFAULT '',
    locale TEXT NOT NULL DEFAULT 'zh-CN' CHECK (locale IN ('zh-CN', 'en-US'))
);
CREATE TABLE archive_message (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    room_id TEXT NOT NULL,
    event_id TEXT NOT NULL UNIQUE,
    sender TEXT NOT NULL,
    sent_at TEXT NOT NULL,
    body TEXT NOT NULL,
    message_type TEXT NOT NULL,
    received_at TEXT NOT NULL,
    search_vector TEXT GENERATED ALWAYS AS (lower(coalesce(body, ''))) STORED
);
CREATE INDEX archive_message_tenant_time_ix ON archive_message (tenant_id, sent_at DESC);
CREATE INDEX archive_message_room_ix ON archive_message (tenant_id, room_id, sent_at DESC);
CREATE INDEX archive_message_search_ix ON archive_message (search_vector);
CREATE TABLE archive_attachment (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    event_id TEXT NOT NULL UNIQUE,
    room_id TEXT NOT NULL,
    sender TEXT NOT NULL,
    sent_at TEXT NOT NULL,
    message_type TEXT NOT NULL,
    filename TEXT,
    content_type TEXT,
    media_url TEXT,
    size_bytes INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL CHECK (status IN ('stored', 'failed')),
    error TEXT,
    content BLOB,
    received_at TEXT NOT NULL
);
CREATE INDEX archive_attachment_tenant_time_ix ON archive_attachment (tenant_id, sent_at DESC);
";

    fn test_directory() -> tempfile::TempDir {
        let root = Path::new(env!("CARGO_MANIFEST_DIR"))
            .parent()
            .expect("archiver 目录应位于仓库内");
        let base = root.join(".tmp").join("libsql-archiver-tests");
        std::fs::create_dir_all(&base).expect("无法创建 libSQL 测试目录");
        tempfile::Builder::new()
            .prefix("archiver-")
            .tempdir_in(&base)
            .expect("无法创建 libSQL 测试临时目录")
    }

    async fn fixture_connection(path: &Path) -> libsql::Connection {
        let database = LibSqlBuilder::new_local(path)
            .build()
            .await
            .expect("无法打开 libSQL 测试数据库");
        database.connect().expect("无法连接 libSQL 测试数据库")
    }

    fn timestamp(raw: &str) -> DateTime<Utc> {
        DateTime::parse_from_rfc3339(raw)
            .expect("测试时间常量必须合法")
            .with_timezone(&Utc)
    }

    fn truncate_micros(value: DateTime<Utc>) -> DateTime<Utc> {
        DateTime::parse_from_rfc3339(&value.to_rfc3339_opts(SecondsFormat::Micros, true))
            .expect("截断后的时间必须合法")
            .with_timezone(&Utc)
    }

    #[tokio::test]
    async fn local_libsql_round_trips_archive_operations() {
        let directory = test_directory();
        let path = directory.path().join("archive.db");
        let fixture = fixture_connection(&path).await;
        fixture
            .execute_batch(LIBSQL_ARCHIVE_SCHEMA)
            .await
            .expect("无法创建归档测试结构");

        let tenant = Uuid::new_v4();
        let other_tenant = Uuid::new_v4();
        let tenant_slug = format!("archive-{tenant}");
        let other_slug = format!("archive-{other_tenant}");
        let created_at = "2026-01-02T03:04:05.000000Z";
        for (id, slug) in [(&tenant, &tenant_slug), (&other_tenant, &other_slug)] {
            fixture
                .execute(
                    "INSERT INTO app_tenant (id, slug, name, status, created_at, updated_at)
                     VALUES (?1, ?2, '归档测试', 'active', ?3, ?3)",
                    (id.to_string(), slug.as_str(), created_at),
                )
                .await
                .expect("无法插入测试租户");
        }

        let store = ArchiveStore::connect(&format!("file:{}", path.display()), None)
            .await
            .expect("无法连接本地 libSQL 归档存储");
        assert_eq!(
            store.tenant_id(&tenant_slug).await.expect("租户解析失败"),
            tenant
        );
        assert_eq!(
            store
                .tenant_id(&other_slug)
                .await
                .expect("第二租户解析失败"),
            other_tenant
        );
        assert!(store.tenant_id("missing-tenant").await.is_err());

        let first_sent = timestamp("2026-01-02T03:04:06.123456Z");
        let second_sent = timestamp("2026-01-02T03:04:07.000001Z");
        let third_sent = timestamp("2026-01-02T03:04:08.654321Z");
        let decoy_sent = timestamp("2026-01-02T03:04:09.000000Z");
        let other_sent = timestamp("2026-01-02T03:04:10.000000Z");

        let first_event = format!("$event-{}", Uuid::new_v4());
        let second_event = format!("$event-{}", Uuid::new_v4());
        let third_event = format!("$event-{}", Uuid::new_v4());
        let decoy_event = format!("$event-{}", Uuid::new_v4());
        let other_event = format!("$event-{}", Uuid::new_v4());

        let messages = [
            NewMessage {
                tenant_id: tenant,
                room_id: "!room:matrix.test",
                event_id: &first_event,
                sender: "@alice:matrix.test",
                sent_at: first_sent,
                body: "Budget 50%_done",
                message_type: "text",
            },
            NewMessage {
                tenant_id: tenant,
                room_id: "!room:matrix.test",
                event_id: &second_event,
                sender: "@alice:matrix.test",
                sent_at: second_sent,
                body: "budget review",
                message_type: "notice",
            },
            NewMessage {
                tenant_id: tenant,
                room_id: "!other:matrix.test",
                event_id: &third_event,
                sender: "@bob:matrix.test",
                sent_at: third_sent,
                body: "预算 其他房间",
                message_type: "text",
            },
            NewMessage {
                tenant_id: tenant,
                room_id: "!room:matrix.test",
                event_id: &decoy_event,
                sender: "@alice:matrix.test",
                sent_at: decoy_sent,
                body: "Budget 50x_done",
                message_type: "text",
            },
            NewMessage {
                tenant_id: other_tenant,
                room_id: "!room:matrix.test",
                event_id: &other_event,
                sender: "@alice:matrix.test",
                sent_at: other_sent,
                body: "Budget 50%_done",
                message_type: "text",
            },
        ];
        assert!(store
            .insert(&messages[0])
            .await
            .expect("写入第一条消息失败"));
        assert!(!store
            .insert(&messages[0])
            .await
            .expect("重复写入应返回 false"));
        for message in &messages[1..] {
            assert!(store.insert(message).await.expect("写入消息失败"));
        }
        assert_eq!(store.count(tenant).await.expect("统计失败"), 4);
        assert_eq!(store.count(other_tenant).await.expect("统计失败"), 1);

        let search = |query: Option<&str>, limit: i64| SearchFilter {
            tenant_id: tenant,
            query: query.map(ToOwned::to_owned),
            limit,
            ..SearchFilter::default()
        };

        let budget = store
            .search(&search(Some("budget"), 20))
            .await
            .expect("检索失败");
        assert_eq!(
            budget
                .iter()
                .map(|hit| hit.event_id.as_str())
                .collect::<Vec<_>>(),
            vec![
                decoy_event.as_str(),
                second_event.as_str(),
                first_event.as_str()
            ],
            "大小写无关匹配、排序与租户隔离错误"
        );

        let review = store
            .search(&search(Some("BUDGET   REVIEW"), 20))
            .await
            .expect("多词检索失败");
        assert_eq!(review.len(), 1);
        assert_eq!(review[0].event_id, second_event);

        let tokens = store
            .search(&search(Some("budget done"), 20))
            .await
            .expect("词元检索失败");
        assert_eq!(
            tokens
                .iter()
                .map(|hit| hit.event_id.as_str())
                .collect::<Vec<_>>(),
            vec![decoy_event.as_str(), first_event.as_str()],
            "全部词元必须以 AND 语义匹配"
        );

        let literal = store
            .search(&search(Some("50%_done"), 20))
            .await
            .expect("字面检索失败");
        assert_eq!(literal.len(), 1, "LIKE 通配符未被转义");
        assert_eq!(literal[0].event_id, first_event);

        let wildcard = store
            .search(&search(Some("%"), 20))
            .await
            .expect("通配符检索失败");
        assert_eq!(wildcard.len(), 1, "单独的百分号必须按字面匹配");
        assert_eq!(wildcard[0].event_id, first_event);

        let chinese = store
            .search(&search(Some("预算"), 20))
            .await
            .expect("中文检索失败");
        assert_eq!(chinese.len(), 1);
        assert_eq!(chinese[0].event_id, third_event);

        let limited = store
            .search(&search(None, 2))
            .await
            .expect("空查询检索失败");
        assert_eq!(
            limited
                .iter()
                .map(|hit| hit.event_id.as_str())
                .collect::<Vec<_>>(),
            vec![decoy_event.as_str(), third_event.as_str()],
            "无查询时排序与上限错误"
        );

        let filtered = store
            .search(&SearchFilter {
                tenant_id: tenant,
                query: Some("预算".to_string()),
                room_id: Some("!other:matrix.test".to_string()),
                sender: Some("@bob:matrix.test".to_string()),
                from: Some(third_sent),
                to: Some(third_sent),
                limit: 20,
            })
            .await
            .expect("过滤检索失败");
        assert_eq!(filtered.len(), 1);
        assert_eq!(filtered[0].event_id, third_event);

        let outside_range = store
            .search(&SearchFilter {
                tenant_id: tenant,
                from: Some(second_sent),
                to: Some(third_sent),
                limit: 20,
                ..SearchFilter::default()
            })
            .await
            .expect("范围检索失败");
        assert_eq!(
            outside_range
                .iter()
                .map(|hit| hit.event_id.as_str())
                .collect::<Vec<_>>(),
            vec![third_event.as_str(), second_event.as_str()]
        );

        let attachment_event = format!("$attachment-{}", Uuid::new_v4());
        let attachment_sent = timestamp("2026-01-02T03:05:00.123456Z");
        let bytes: &[u8] = b"decrypted media bytes";
        let attachment = NewAttachment {
            tenant_id: tenant,
            room_id: "!room:matrix.test",
            event_id: &attachment_event,
            sender: "@alice:matrix.test",
            sent_at: attachment_sent,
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
            .expect("重复写入附件应返回 false"));
        let stored = store
            .attachment(tenant, &attachment_event)
            .await
            .expect("读取附件失败")
            .expect("附件不存在");
        assert_eq!(stored.tenant_id, tenant);
        assert_eq!(stored.event_id, attachment_event);
        assert_eq!(stored.room_id, "!room:matrix.test");
        assert_eq!(stored.sender, "@alice:matrix.test");
        assert_eq!(stored.sent_at, truncate_micros(attachment_sent));
        assert_eq!(stored.message_type, "image");
        assert_eq!(stored.filename.as_deref(), Some("photo.png"));
        assert_eq!(stored.content_type.as_deref(), Some("image/png"));
        assert_eq!(stored.media_url.as_deref(), Some("mxc://matrix.test/photo"));
        assert_eq!(stored.size_bytes, bytes.len() as i64);
        assert_eq!(stored.status, "stored");
        assert!(stored.error.is_none());
        assert_eq!(stored.content.as_deref(), Some(bytes));
        assert!(
            store
                .attachment(other_tenant, &attachment_event)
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
            sent_at: attachment_sent,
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
        assert_eq!(store.count(tenant).await.expect("统计失败"), 4);

        {
            let mut rows = fixture
                .query(
                    "SELECT tenant_id, sent_at, received_at, search_vector
                       FROM archive_message
                      WHERE event_id = ?1",
                    [first_event.as_str()],
                )
                .await
                .expect("读取原始归档消息失败");
            let row = rows
                .next()
                .await
                .expect("读取原始归档消息失败")
                .expect("原始归档消息不存在");
            let raw_tenant = row.get::<String>(0).expect("tenant_id 列类型错误");
            let raw_sent_at = row.get::<String>(1).expect("sent_at 列类型错误");
            let raw_received_at = row.get::<String>(2).expect("received_at 列类型错误");
            let raw_search = row.get::<String>(3).expect("search_vector 列类型错误");
            assert_eq!(raw_tenant, tenant.to_string(), "UUID 必须为规范小写文本");
            assert_eq!(raw_sent_at, "2026-01-02T03:04:06.123456Z");
            assert_eq!(raw_received_at.len(), 27, "received_at 必须为微秒固定格式");
            assert!(raw_received_at.ends_with('Z'));
            libsql_timestamp(&row, 2, "received_at").expect("received_at 必须可解析");
            assert_eq!(raw_search, "budget 50%_done");
        }

        {
            let mut attachment_rows = fixture
                .query(
                    "SELECT received_at, typeof(content) FROM archive_attachment WHERE event_id = ?1",
                    [attachment_event.as_str()],
                )
                .await
                .expect("读取原始归档附件失败");
            let attachment_row = attachment_rows
                .next()
                .await
                .expect("读取原始归档附件失败")
                .expect("原始归档附件不存在");
            assert_eq!(
                attachment_row
                    .get::<String>(0)
                    .expect("received_at 列类型错误")
                    .len(),
                27
            );
            assert_eq!(
                attachment_row.get::<String>(1).expect("content 类型错误"),
                "blob"
            );
        }

        drop(fixture);
        drop(store);
        drop(directory);
    }

    #[tokio::test]
    async fn local_libsql_accepts_plain_path() {
        let directory = test_directory();
        let path = directory.path().join("plain.db");
        let fixture = fixture_connection(&path).await;
        fixture
            .execute_batch(LIBSQL_ARCHIVE_SCHEMA)
            .await
            .expect("无法创建归档测试结构");
        let tenant = Uuid::new_v4();
        let slug = format!("plain-{tenant}");
        fixture
            .execute(
                "INSERT INTO app_tenant (id, slug, name, status, created_at, updated_at)
                 VALUES (?1, ?2, '路径测试', 'active', ?3, ?3)",
                (
                    tenant.to_string(),
                    slug.as_str(),
                    "2026-01-02T03:04:05.000000Z",
                ),
            )
            .await
            .expect("无法插入测试租户");
        let store = ArchiveStore::connect(&path.to_string_lossy(), None)
            .await
            .expect("本地路径应可直接连接");
        assert_eq!(store.tenant_id(&slug).await.expect("租户解析失败"), tenant);
        assert_eq!(store.count(tenant).await.expect("统计失败"), 0);
        drop(fixture);
        drop(store);
        drop(directory);
    }

    #[tokio::test]
    async fn archives_and_searches_within_one_tenant() {
        let Ok(dsn) = std::env::var("ATRIUM_ARCHIVER_TEST_DATABASE_URL") else {
            return;
        };
        let store = ArchiveStore::connect(&dsn, None)
            .await
            .expect("归档存储连接失败");
        let admin = store.postgres_client();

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
            room_id: "!room:matrix.test",
            event_id: &second_event,
            sender: "@bob:matrix.test",
            sent_at,
            body: "预算 其他租户",
            message_type: "text",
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
        let store = ArchiveStore::connect(&dsn, None)
            .await
            .expect("归档存储连接失败");
        let admin = store.postgres_client();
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
