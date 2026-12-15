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

## 运行时设置存储

数据库同时保存管理控制台维护的运行时配置，表为 `app_setting`。键名由 `internal/platform/settings/catalog.go` 唯一定义，每项包含稳定的键、规范环境变量名、控制台分组与标签、输入类型、取值范围与是否属于部署镜像；密钥类设置只保存值并以空白输入表示保持现状。

配置优先级为代码默认值 < 数据库设置。进程启动时先读取引导环境变量（数据库连接、监听地址、签发者、TLS、签名密钥、字段密钥、管理令牌摘要、秘密提供者、日志等），打开数据库并完成结构对账，然后读取 `app_setting` 快照构造完整配置。首次启动时，目录中尚未存在且环境变量非空的项会被补种一次，用于旧部署迁移；此后环境变量不再覆盖数据库。`syncsd` 使用同一数据库快照，因此不需要 TLS 或签发者配置即可启动。

`settings.Service.Initialize` 返回以规范环境变量名为键的快照，`config.LoadWith` 与 `config.LoadSyncWith` 接受该快照；`settings.Service.Save` 校验后只写数据库，不再修改进程环境。环境文件仅作为部署产物保留，并为 Matrix/MAS 工具镜像 SMTP 与 Matrix 值。

## 统一访问层

`internal/platform/database` 暴露数据库、专用连接、事务与结果接口，所有存储方法只依赖 `Executor` 接口：

- **连接与事务**：PostgreSQL 使用 pgx 原生连接池；libSQL 使用 `database/sql`，远程走 Hrana，本地走纯 Go 的 SQLite 驱动。libSQL 事务以 `BEGIN IMMEDIATE` 开始，提前获得写入串行化；PostgreSQL 继续使用行锁与 `SELECT ... FOR UPDATE`。
- **参数改写**：存储层统一使用 PostgreSQL 风格的 `$n` 位置参数。libSQL 执行前把占位符改写为 `?`，按出现顺序重排参数并支持同一参数多次引用。
- **参数与结果转换**：libSQL 驱动在写入前转换 `uuid.UUID`（文本）、`time.Time`（UTC 微秒固定格式）、布尔值（`0/1`）、文本数组（JSON 文本）与 JSON 值；读取时自动还原 UUID、时间、数组、布尔与数值类型。PostgreSQL 路径直接交给 pgx 原生编解码。
- **语句翻译**：libSQL 路径会处理存储层实际使用的 PostgreSQL 表达：去除类型转换（`::uuid`、`::text`、`::timestamptz`、`::inet` 等）、把 `ILIKE` 转为 `LIKE`、把 `now()` 转为固定格式的 UTC 时间表达式、把 `strpos` 转为 `instr`、把 `btrim` 转为 `trim`、把 `host(source_ip)` 转为列值，并移除 `FOR UPDATE`（由事务写锁保证互斥）。无法等价翻译的语句（例如 `SKIP LOCKED`、`FOR SHARE`、`unnest`、`DISTINCT ON`、`to_regclass` 或未知类型转换）会直接返回错误，不会静默执行。
- **错误分类**：`IsUniqueViolation`、`IsForeignKeyViolation` 与 `ErrNoRows` 在两种后端上语义一致，存储层不再判断数据库专用错误码。
- **专用连接与锁**：PostgreSQL 的数据库结构对账锁和同步消费锁使用 `pg_advisory_lock`。libSQL 使用 `runtime_lock` 表中的租约行：获取时检查未过期占用，释放时停止续期并删除行，进程异常退出后租约到期自动失效。
- **审计只追加**：PostgreSQL 使用触发器与事务级设置 `atrium.audit_prune` 控制清理例外；libSQL 使用同名触发器与事务内许可表 `audit_prune_permit`，清理函数在同一事务内写入并清除许可，正常提交后不会留下可绕过的状态。
- **平台身份触发器**：数据库结构初始化或对账时在两种后端都确保安装账号租户变化时同步更新 `platform_identity_member.tenant_id` 的触发器。

## 数据库结构与自动对账

Atrium 只为每个后端维护一份最新完整结构，分别位于 `schema/postgres.sql` 与 `schema/libsql.sql`，由 `schema` 包嵌入并通过 `schema.For(dialect)` 读取。最新结构文件就是唯一事实来源；仓库不再保存版本化迁移文件、迁移历史、校验和清单或升级路径。种子数据使用幂等写入（PostgreSQL 使用 `ON CONFLICT DO NOTHING`，libSQL 使用 `INSERT OR IGNORE`），既可以初始化空数据库，也可以在已有数据库对账时只补充缺失行。

`schema_state` 表只保留一行（`singleton`、`initialized_at`、`schema_hash`）。`schema_hash` 是最新结构脚本规范化后的 SHA-256 指纹（统一换行符并去除首尾空白），用于快速判断数据库是否已经与当前程序的结构一致。`Store.EnsureSchema(ctx)` 在 `identityd serve`、`identityd bootstrap`、`syncsd` 启动以及安装程序初始化流程中自动执行；命令行还提供 `identityd schema plan` 诊断当前差异与待人工处理项，以及 `identityd schema apply` 显式执行安全自动对账。

自动对账按以下顺序执行：

1. 获取当前后端的写锁：PostgreSQL 在专用连接上获取 `pg_advisory_lock(hashtext('atrium.schema'))`；libSQL 使用 `BEGIN IMMEDIATE`。并发启动的多个进程会在写锁上串行等待，只有第一个进程执行初始化或对账，其余进程随后看到匹配指纹直接返回。
2. 若 `schema_state` 表、`schema_hash` 列与标记行都存在且指纹等于最新结构指纹，立即释放锁并返回，不执行结构内省。
3. 若当前数据库没有任何数据表（PostgreSQL 检查 `current_schema()` 中基表；libSQL 检查 `sqlite_master` 中排除内部表的普通表），在同一个事务内按声明顺序执行最新完整结构文件并写入 `schema_state` 标记行。
4. 否则进入已有数据库对账：先按最新结构在隔离的临时目标中构建期望目录（PostgreSQL 在同一事务内创建临时模式并执行最新结构，随后删除该模式并恢复 `search_path`；libSQL 在内存数据库中执行最新结构），再内省实际数据库目录并计算差异。实际库中的额外表会保留并在计划中提示，不会被删除；libSQL 对不属于最新结构的额外表不做详细解析，避免无关表的特殊语句阻塞对账。
5. 所有差异先完整规划，只有安全变更会被执行；自动规划与执行在同一个事务中完成。libSQL 支持事务内结构变更，PostgreSQL 的结构变更同样在事务内提交；任一语句失败都会整体回滚，不会留下部分应用的结构或标记。

以下安全增量变更会自动执行，且保留全部现有数据：

- 缺失的表，按外键依赖顺序创建，并补齐这些表在最新结构中的索引与触发器。
- 缺失的可空列或带默认值的普通列。SQLite 只自动添加满足 `ALTER TABLE ADD COLUMN` 限制的列：默认值必须是常量，且新列不能是生成列或带主键、唯一、外键约束；表达式默认值或约束列需要重建表。PostgreSQL 自动添加可空、带默认值且不涉及生成列、主键、唯一、外键约束的列；列级检查约束随原始列定义一并创建。
- 缺失的索引、触发器以及 PostgreSQL 函数。
- 定义发生变化的触发器与 PostgreSQL 函数：先在事务内删除旧触发器，再按最新结构重建；函数使用 `CREATE OR REPLACE FUNCTION`。
- 内置权限、角色、角色权限绑定与审计链起点等种子数据只补充缺失行，不覆盖已有业务数据或已推进的审计链头。

以下破坏性或含义不明确的差异不会自动执行，也不会猜测重命名或重建方案，`EnsureSchema` 会返回 `store.ErrSchemaConflict` 并列出具体人工操作：

- 现有表存在最新结构之外的列（列出 `ALTER TABLE ... DROP COLUMN`）。
- 现有列的类型、可空性、默认值、生成列表达式或存储方式不一致（PostgreSQL 列出 `ALTER COLUMN ... TYPE`、`SET/DROP NOT NULL`、`SET/DROP DEFAULT` 等操作；SQLite 要求重建表）。
- 现有表的主键、外键、唯一约束、检查约束与最新结构不同，或缺失/多余约束（PostgreSQL 列出 `ALTER TABLE ... ADD/DROP CONSTRAINT`；SQLite 需要重建表）。
- 现有索引定义变化或存在多余索引（列出 `DROP INDEX` 与重建语句），或现有表存在多余/被移除的触发器（列出 `DROP TRIGGER`）。
- SQLite 无法通过 `ALTER TABLE` 完成的生成列变更、约束变更或类型/可空性变更（明确要求操作人员重建表）。

Atrium 不提供破坏性自动执行的开关或环境变量：默认行为就是仅执行安全变更、对破坏性差异快速失败。删除列、删除表、重建 SQLite 表或变更约束需要操作人员在备份后显式执行，避免生产环境因一次误配置或无意的结构差异发生静默数据丢失。已被判定为破坏性的对账不会修改数据库中的任何对象，也不会更新 `schema_state.schema_hash`。

已有数据库状态的处理方式：

- 当前结构且带指纹的数据库直接跳过内省。
- 此前已有 `schema_state` 标记但缺少 `schema_hash` 列的数据库会自动添加该列并更新指纹，表结构与数据保持不变。
- 此前由版本化迁移脚本创建、缺少 `schema_state` 的 Atrium 数据库按实际表结构对账；差异为可空列、默认列、缺失表、索引、触发器、函数等增量时自动补齐并写入标记，出现不兼容类型、约束或多余列时快速失败并给出操作清单。
- 仅包含业务或历史无关表的非空数据库不会被整体拒绝，额外表保留并报告，Atrium 所需表与对象按安全增量规则补齐。

数据库结构的新需求应直接修改两份最新结构文件并保持变更可增量应用；如果确实需要破坏性结构变更，必须在受控维护窗口由操作人员备份并处理现有数据，不通过版本化迁移历史猜测执行。

对账器采用针对 PostgreSQL 与 libSQL 目录的定向比较实现，没有引入通用模式迁移库。评估 Atlas Go SDK v1.4 时确认其 SQLite 内省不包含触发器，模式模型中也没有触发器与函数对象，无法可靠覆盖当前结构中的触发器、函数、生成列、部分索引与表达式索引，因此保留最新结构文件为唯一来源的定向实现更符合现有能力范围。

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

普通单元测试与数据库结构对账测试不需要外部数据库；本地 libSQL 测试文件统一创建在仓库根目录的 `.tmp/` 下并在测试结束后删除。目录对账与指纹单元测试位于 `internal/platform/schemadiff`：

```bash
go test ./...
go test ./internal/platform/schemadiff
go test -tags integration ./internal/identity/... ./internal/setup ./internal/platform/...
```

使用本地 libSQL 运行集成测试（每个测试自动获得 `.tmp/libsql-tests/` 下的独立文件）：

```bash
ATRIUM_TEST_DATABASE_URL='file:.tmp/atrium-integration.db' \
  go test -tags integration ./internal/identity/... ./internal/setup ./internal/platform/...
```

使用 PostgreSQL 运行同一套集成测试时，把 `ATRIUM_TEST_DATABASE_URL` 指向具备建表权限的测试数据库；数据库结构对账测试会创建独立的临时模式并在结束后删除。对账测试覆盖空库初始化、幂等跳过、安全增量补齐、旧结构接管、无关表保留、破坏性差异快速失败与并发启动串行化。远程 libSQL 测试可同时设置 `ATRIUM_TEST_DATABASE_AUTH_TOKEN`。PostgreSQL 集成测试包会共享同一数据库，建议使用 `-p 1` 串行运行测试包。
