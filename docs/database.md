# 数据库层

Atrium 的账号服务器、同步服务、安装程序与归档清理共用同一套数据访问代码：`internal/identity/store` 中的查询只写一份，底层由 `internal/platform/database` 统一适配 PostgreSQL 与 libSQL（Turso）。业务方法、事务边界、审计链与表结构定义不随数据库后端分叉。

## 连接配置

数据库地址由 `ATRIUM_DATABASE_URL` 指定，连接串协议决定后端：

| 地址形式 | 后端 | 说明 |
| --- | --- | --- |
| `postgres://...`、`postgresql://...` | PostgreSQL | 支持 libpq 连接参数，连接池与原生 pgx 行为保持不变 |
| `libsql://<主机>` | 远程 Turso/libSQL | 通过 Hrana 协议连接；必须同时设置访问令牌 |
| `file:/绝对路径/atrium.db`、`file:相对路径.db` | 本地 libSQL/SQLite | 单文件数据库，自动启用外键、WAL 与忙等待 |
| 本地文件路径（例如 `/var/lib/atrium/atrium.db` 或 `C:\atrium\atrium.db`） | 本地 libSQL/SQLite | 与 `file:` 等价，适合原生部署 |

远程 `libsql://` 连接必须通过 `ATRIUM_DATABASE_AUTH_TOKEN` 提供访问令牌。令牌通过秘密提供者解析，也可由文件、命令或 Vault 提供键 `database_auth_token`。缺少令牌、地址协议未知、远程地址携带查询参数或连接串无法解析时，配置加载会立即报错，不会延迟到首次请求。

示例：

```dotenv
# PostgreSQL（默认）
ATRIUM_DATABASE_URL=postgres://atrium:口令@127.0.0.1:5432/atrium?sslmode=disable

# 远程 Turso/libSQL
# ATRIUM_DATABASE_URL=libsql://atrium-example.turso.io
# ATRIUM_DATABASE_AUTH_TOKEN=<访问令牌>

# 本地 libSQL 文件
# ATRIUM_DATABASE_URL=file:/var/lib/atrium/atrium.db
```

安装程序（命令行、原生服务与浏览器向导）使用同一套地址解析：PostgreSQL 会在目标库不存在时连接维护库并自动创建数据库；本地 libSQL 会创建父目录与数据库文件；远程 libSQL 只检查连通性与版本，不会尝试创建数据库。安装界面的“数据库连接串”与“libSQL 访问令牌”输入框同时接受上述形式；环境文件会写入 `ATRIUM_DATABASE_AUTH_TOKEN`（非空时），归档参与者对应写入 `ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN`。

## 统一访问层

`internal/platform/database` 暴露数据库、专用连接、事务与结果接口，所有存储方法只依赖 `Executor` 接口：

- **连接与事务**：PostgreSQL 使用 pgx 原生连接池；libSQL 使用 `database/sql`，远程走 Hrana，本地走纯 Go 的 SQLite 驱动。libSQL 事务以 `BEGIN IMMEDIATE` 开始，提前获得写入串行化；PostgreSQL 继续使用行锁与 `SELECT ... FOR UPDATE`。
- **参数改写**：存储层统一使用 PostgreSQL 风格的 `$n` 位置参数。libSQL 执行前把占位符改写为 `?`，按出现顺序重排参数并支持同一参数多次引用。
- **参数与结果转换**：libSQL 驱动在写入前转换 `uuid.UUID`（文本）、`time.Time`（UTC 微秒固定格式）、布尔值（`0/1`）、文本数组（JSON 文本）与 JSON 值；读取时自动还原 UUID、时间、数组、布尔与数值类型。PostgreSQL 路径直接交给 pgx 原生编解码。
- **语句翻译**：libSQL 路径会处理存储层实际使用的 PostgreSQL 表达：去除类型转换（`::uuid`、`::text`、`::timestamptz`、`::inet` 等）、把 `ILIKE` 转为 `LIKE`、把 `now()` 转为固定格式的 UTC 时间表达式、把 `strpos` 转为 `instr`、把 `btrim` 转为 `trim`、把 `host(source_ip)` 转为列值，并移除 `FOR UPDATE`（由事务写锁保证互斥）。无法等价翻译的语句（例如 `SKIP LOCKED`、`FOR SHARE`、`unnest`、`DISTINCT ON`、`to_regclass` 或未知类型转换）会直接返回错误，不会静默执行。
- **错误分类**：`IsUniqueViolation`、`IsForeignKeyViolation` 与 `ErrNoRows` 在两种后端上语义一致，存储层不再判断数据库专用错误码。
- **专用连接与锁**：PostgreSQL 的数据库结构初始化锁和同步消费锁使用 `pg_advisory_lock`。libSQL 使用 `runtime_lock` 表中的租约行：获取时检查未过期占用，释放时停止续期并删除行，进程异常退出后租约到期自动失效。
- **审计只追加**：PostgreSQL 使用触发器与事务级设置 `atrium.audit_prune` 控制清理例外；libSQL 使用同名触发器与事务内许可表 `audit_prune_permit`，清理函数在同一事务内写入并清除许可，正常提交后不会留下可绕过的状态。
- **平台身份触发器**：数据库结构初始化时在两种后端都安装账号租户变化时同步更新 `platform_identity_member.tenant_id` 的触发器。

## 数据库结构初始化

Atrium 只维护每个后端一份当前数据库结构，分别位于 `schema/postgres.sql` 与 `schema/libsql.sql`，由 `schema` 包嵌入并通过 `schema.For(dialect)` 读取。仓库没有版本化迁移文件、迁移历史、校验和记录或升级路径；结构文件使用普通 `CREATE` 与种子 `INSERT` 语句，只用于初始化全新空数据库。

每个结构文件都创建单行 `schema_state` 表（`singleton`、`initialized_at`），它是唯一的初始化标记。`Store.EnsureSchema(ctx)` 在 `identityd serve`、`identityd bootstrap`、`syncsd` 启动以及安装程序初始化流程中调用：

1. 获取当前后端的写锁：PostgreSQL 在专用连接上获取 `pg_advisory_lock(hashtext('atrium.schema'))`；libSQL 使用 `BEGIN IMMEDIATE`。
2. 若 `schema_state` 已存在标记行，立即释放锁并返回，不修改任何对象。
3. 若标记不存在且当前数据库（PostgreSQL 使用 `current_schema()`，libSQL 检查 `sqlite_master` 中非内部表）没有任何数据表，则在同一个事务内执行该后端的完整结构文件、写入 `schema_state` 标记行并提交。
4. 若标记不存在但数据库中已存在任何数据表（包括旧版本结构、部分结构或无关数据表），立即返回 `ErrIncompatibleSchema`，错误信息为“数据库结构不兼容：数据库不为空且缺少 schema_state 初始化标记，请使用全新的空数据库重新初始化”。不会尝试修复、接管或兼容旧结构。
5. 并发启动的多个进程会在写锁上串行等待，只有第一个进程执行初始化，其余进程看到标记后直接返回。

数据库结构发生变化时，必须使用全新的空数据库重新初始化，不能原地升级。此前创建的旧结构数据库没有 `schema_state` 标记，启动时会被上述检查拒绝。

libSQL 的 `search_vector` 无法使用 PostgreSQL 的 `tsvector` 与 GIN 索引，结构文件将其实现为小写正文的生成列并建立普通索引，归档检索在 libSQL 上使用大小写无关的匹配方式；PostgreSQL 继续使用全文检索与 GIN 索引。

## 类型与语义约定

| 逻辑类型 | PostgreSQL | libSQL/SQLite | 说明 |
| --- | --- | --- | --- |
| UUID | `uuid` | `TEXT` | 规范小写字符串，空值用 `NULL` |
| 时间 | `timestamptz` | `TEXT` | UTC，固定格式 `2006-01-02T15:04:05.000000Z`，微秒精度 |
| 布尔 | `boolean` | `INTEGER` | 仅 `0/1`，附带 `CHECK` 约束 |
| 二进制 | `bytea` | `BLOB` | 令牌摘要、密钥材料、附件内容等 |
| JSON | `jsonb` | `TEXT` | 以 `json_valid` 约束校验 |
| 文本数组 | `text[]` | `TEXT` | JSON 数组文本，附带数组类型约束 |
| 自增序列 | `bigserial` | `INTEGER PRIMARY KEY AUTOINCREMENT` | 审计与事件序号删除后不复用 |
| IP 地址 | `inet` | `TEXT` | 查询时 PostgreSQL 使用 `host()`，libSQL 直接读取文本 |
| 搜索向量 | `tsvector` 生成列 + GIN | `TEXT` 生成列 + 普通索引 | 检索表达式按后端区分 |

需要留意的行为差异：

- libSQL 的字符串大小写转换与 `LIKE` 仅对 ASCII 字符完全等价于 PostgreSQL；中文等非 ASCII 文本的精确大小写折叠仍按原样比较。
- libSQL 本地文件为单写者模型，事务开始即获取写锁，写入并发由 `_busy_timeout=5000` 排队；长事务会阻塞其他写入，应用层应保持事务短小。
- libSQL 远程连接与消费锁依赖数据库端时间与各节点时钟；多节点部署应保持节点时间同步，租约时长为 30 秒、续期间隔为 10 秒。
- 同一本地 libSQL 文件只应由同一组服务共享；备份应在停止服务或使用 SQLite 在线备份方式时进行，不能使用 `pg_dump`。
- 存储层查询不使用 `SKIP LOCKED`、`DISTINCT ON`、JSON 操作符或 PostgreSQL 专用数组运算；新增查询时如果出现无法翻译的表达式，应改写为两后端均支持的标准 SQL，而不是增加静默回退。

## 测试

普通单元测试与数据库结构初始化测试不需要外部数据库；本地 libSQL 测试文件统一创建在仓库根目录的 `.tmp/` 下并在测试结束后删除：

```bash
go test ./...
go test -tags integration ./internal/identity/... ./internal/setup ./internal/platform/...
```

使用本地 libSQL 运行集成测试（每个测试自动获得 `.tmp/libsql-tests/` 下的独立文件）：

```bash
ATRIUM_TEST_DATABASE_URL='file:.tmp/atrium-integration.db' \
  go test -tags integration ./internal/identity/... ./internal/setup ./internal/platform/...
```

使用 PostgreSQL 运行同一套集成测试时，把 `ATRIUM_TEST_DATABASE_URL` 指向具备建表权限的测试数据库；数据库结构初始化测试会创建独立的临时模式并在结束后删除。远程 libSQL 测试可同时设置 `ATRIUM_TEST_DATABASE_AUTH_TOKEN`。PostgreSQL 集成测试包会共享同一数据库，建议使用 `-p 1` 串行运行测试包。
