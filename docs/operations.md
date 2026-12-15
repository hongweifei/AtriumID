# 运维手册

## 密钥与轮换

### 签名密钥

签名密钥位于 `ATRIUM_SIGNING_KEY_DIR`，每个 `.pem` 文件是一把 RSA 至少 2048 位或 P-256 的 ECDSA 私钥（PKCS#1、SEC1 或 PKCS#8）。密钥标识取 JWK 拇指纹，与文件名无关。

文件名以基本格式时间戳开头（`20060102T150405Z`，后接 `-` 与任意说明）时按该时间排序；否则按文件修改时间排序。容器镜像中的文件修改时间不可靠，因此生产环境一律使用时间戳前缀。

只挂载单个密钥文件时设置 `ATRIUM_SIGNING_KEY_FILE`，它优先于目录；同一套时间戳规则按文件名（不含路径）判断。

轮换步骤：

1. 在目录中新增一把密钥文件，时间戳晚于现有全部密钥，例如 `20270101T000000Z-signing.pem`。
2. 以平台服务凭据调用 `POST /admin/v1/signing-keys/reload`，可携带 `{"active_kid":"<新密钥标识>"}` 立即切换签名密钥。接口从磁盘重新读取密钥，并把新密钥并入内存密钥环；旧密钥继续出现在 JWKS 中用于验签，不会因文件删除而立即丢失。未指定 kid 时保持当前活跃密钥。
3. 等待旧密钥签发的全部令牌自然过期（最长 `ATRIUM_REFRESH_TOKEN_TTL`）。
4. 删除旧密钥文件并再次调用重载接口，然后滚动重启以释放旧密钥。

`ATRIUM_SIGNING_ACTIVE_KID` 可显式指定启动时的签名密钥标识，用于固定活跃密钥或回滚。

### 字段密钥

`ATRIUM_FIELD_KEY` 是 32 字节随机数的 base64 编码，用于封装 TOTP 密钥与待确认的绑定材料。生产环境由密钥管理服务注入。更换字段密钥会使既有 TOTP 密钥不可解密，因此轮换必须配合重新绑定流程：先以新旧密钥双写，再切换，最后退役旧密钥。

### 服务凭据

`ATRIUM_ADMIN_TOKEN_SHA256` 是引导管理令牌的摘要。管理接口同时接受携带 `atrium.admin` 权限范围的账号访问令牌，租户管理员的日常操作应使用后者；引导令牌只用于创建租户与初始客户端。

使用账号访问令牌调用 `/admin/v1` 时，令牌必须携带有效的 `sid`，对应会话必须未撤销、未空闲或绝对过期，且会话用户与租户必须和令牌声明一致；否则返回 401。随后按租户/角色多因素策略校验会话 AMR：策略要求 MFA 而会话只有口令（或未经用户验证的通行密钥）时返回 403 `mfa_required`，需要重新登录完成验证。引导服务令牌不绑定会话，保持原有行为并免于该步进验证。

### 密钥提供者

敏感配置统一由 `ATRIUM_SECRETS_PROVIDER` 选择来源，默认 `env`，保持既有环境变量行为：

| 提供者 | 配置 | 行为 |
|---|---|---|
| `env` | 默认 | 只读取进程环境变量 |
| `file` | `ATRIUM_SECRETS_FILE=/path` | 读取 `KEY=VALUE` 行或 JSON 对象；同名值覆盖环境变量 |
| `command` | `ATRIUM_SECRETS_COMMAND='...'` | 执行外部程序，解析其标准输出的 `KEY=VALUE` 行或 JSON 对象；非零退出、超时或格式错误时拒绝启动 |
| `vault` | `ATRIUM_VAULT_ADDRESS`、`ATRIUM_VAULT_TOKEN` | 原生读取 HashiCorp Vault KV v2 的 `data.data`；非 200、超时或格式错误时拒绝启动 |

`file`/`command`/`vault` 是覆盖层：未提供的键仍回落到环境变量，因此可以只覆盖一部分密钥。文件或命令中显式写空值会清除该键。`ATRIUM_SECRETS_COMMAND_TIMEOUT` 默认 15 秒；`ATRIUM_SECRETS_STRICT_PERMISSIONS=true` 会拒绝权限宽于 0600 的密钥文件（Docker secret 通常以 0444 挂载，此时保持默认 false）。

### Vault KV v2

`provider=vault` 在启动时请求：

```text
GET <ATRIUM_VAULT_ADDRESS>/v1/<ATRIUM_VAULT_MOUNT>/data/<ATRIUM_VAULT_PATH>
X-Vault-Token: <ATRIUM_VAULT_TOKEN>
X-Vault-Namespace: <ATRIUM_VAULT_NAMESPACE>   # 仅非空时发送
```

- `ATRIUM_VAULT_MOUNT` 默认 `secret`，`ATRIUM_VAULT_PATH` 默认 `atrium`，`ATRIUM_VAULT_TIMEOUT` 默认 10 秒。
- 只读取 KV v2 响应的 `data.data`，值的名称可用 `ATRIUM_FIELD_KEY` 或 `field_key`，统一归一化为逻辑键。
- 地址必须是 `http(s)` 且不能携带用户信息、查询参数或 fragment；mount/path 会被校验并逐段转义，不能改变请求主机。
- 不跟随重定向；非 200、超时、非字符串值、缺失 `data.data` 或名称非法均使服务拒绝启动。响应正文和令牌不会写入日志或错误消息。
- `ATRIUM_VAULT_TOKEN` 留空时回退到常规 `VAULT_TOKEN`，地址留空时回退到 `VAULT_ADDR`，命名空间留空时回退到 `VAULT_NAMESPACE`。
- Vault 的 AppRole、Kubernetes 或云 IAM 登录应由 Vault Agent 或部署方完成并写入令牌环境；Atrium 不保存 Vault 登录凭据，也不会自动续期。

文件示例（建议 0600）：

```text
ATRIUM_FIELD_KEY=...
ATRIUM_ADMIN_TOKEN_SHA256=...
ATRIUM_JML_SECRET=...
ATRIUM_SMTP_PASSWORD=...
```

Vault 示例：

```bash
ATRIUM_SECRETS_PROVIDER=vault
ATRIUM_VAULT_ADDRESS=https://vault.example.com:8200
ATRIUM_VAULT_TOKEN=...            # 由部署方注入，禁止提交
ATRIUM_VAULT_MOUNT=secret
ATRIUM_VAULT_PATH=atrium
# ATRIUM_VAULT_NAMESPACE=team-a
```

命令示例（AWS/GCP 等云凭据由云厂商 SDK/实例角色提供，Atrium 不保存云凭据）：

```bash
ATRIUM_SECRETS_PROVIDER=command
ATRIUM_SECRETS_COMMAND='aws secretsmanager get-secret-value --secret-id atrium/prod --query SecretString --output text'
```

该命令的 `SecretString` 是包含 `ATRIUM_FIELD_KEY` 等键的 JSON 对象，可直接解析。GCP Secret Manager 或层级化的本地 KMS 代理若输出层级结构，需要一个只输出扁平 `KEY=VALUE`/JSON 的包装程序。命令在服务启动时执行一次，环境变量按原样继承。

可由提供者解析的键：`ATRIUM_DATABASE_URL`、`ATRIUM_DATABASE_AUTH_TOKEN`、`ATRIUM_ADMIN_TOKEN_SHA256`、`ATRIUM_METRICS_TOKEN_SHA256`、`ATRIUM_FIELD_KEY`、`ATRIUM_SIGNING_KEY_DIR`、`ATRIUM_SIGNING_KEY_FILE`、`ATRIUM_SMTP_USERNAME`、`ATRIUM_SMTP_PASSWORD`、`ATRIUM_JML_SECRET`、`ATRIUM_MATRIX_AS_TOKEN`、`ATRIUM_MATRIX_HS_TOKEN`、`ATRIUM_MATRIX_ADMIN_TOKEN`、`ATRIUM_UPSTREAM_CLIENT_SECRET`、`ATRIUM_GITHUB_CLIENT_SECRET`、`ATRIUM_QQ_APP_KEY`、`ATRIUM_WECHAT_APP_SECRET`、`ATRIUM_ALERT_WEBHOOK_SECRET`。其余配置仍是普通环境变量。

密钥值不会写入日志或错误消息；失败只报告来源路径、键名或命令退出状态。使用 `ATRIUM_SIGNING_KEY_FILE` 时只加载单个 PEM，优先于目录。容器部署需把密钥文件挂载进容器，例如 `./secrets/atrium-secrets:/run/secrets/atrium-secrets:ro`，再设置 `ATRIUM_SECRETS_FILE=/run/secrets/atrium-secrets`。

## 时钟同步

所有节点启用 NTP，节点间偏差控制在 1 秒以内；`node_timex_offset_seconds` 绝对值超过 0.5 秒即告警。令牌校验允许 `ATRIUM_CLOCK_SKEW`（默认 5 秒）的偏差，该余量只吸收网络与调度抖动，不能替代时钟同步。

## 降级策略

| 故障 | 认证服务行为 | 说明 |
|---|---|---|
| 数据库不可达（PostgreSQL 或 libSQL/Turso） | 拒绝服务，健康检查返回 503 | 凭证、会话、审计与检测状态都在这里，没有本地副本，无法安全降级 |
| 告警通道不可达 | 登录继续，错误写入日志 | 检测状态保留在数据库，恢复后继续计数 |
| Matrix 房间服务不可达 | 账号服务器继续工作，同步服务按指数退避重试 | 变更事件持久化在中心存储，恢复后按游标追赶 |
| 归档参与者不可达 | 账号服务器与同步服务继续工作 | 加密房间继续收发，归档从参与者恢复后开始，期间消息无法补录 |
| 后通道登出对端不可达 | 本地会话已撤销，投递失败写入日志 | 对端必须以内省结果为准，不能仅依赖后通道通知 |

故障注入演练在预发布环境按季度执行，验证行为与本表一致。

## 认证防护

- 登录、自助注册、找回密码、令牌、内省与撤销接口按来源地址、账号或客户端施加固定窗口速率限制，计数保存在数据库的 `request_rate_limit` 表中，窗口由 `ATRIUM_RATE_LIMIT_WINDOW` 配置，各接口上限见 `.env.example` 的 `ATRIUM_RATE_LIMIT_*`。超限返回 429 与 `Retry-After`；限流存储不可达时请求直接返回 503，不会放行。健康检查与内嵌静态资源不参与限流。
- 设置 `ATRIUM_PASSWORD_MAX_AGE` 后，超过该期限的本地口令在登录时先完成口令校验，随后被拒绝并提示通过找回密码重置；通行密钥与第三方登录不受口令年龄限制。`ATRIUM_PASSWORD_MAX_AGE=0` 关闭过期检查。
- 同一平台身份的关联账号共用一个凭据主账号（`platform_identity.credential_user_id`）：口令、密码历史、TOTP、WebAuthn、恢复码与锁定状态都以主账号为准，但会话、角色、权限与账号状态仍属于本次登录的目标租户账号。主账号选择优先有可用本地口令的 active 关联账号；只有全部关联账号都没有口令时才回退到无口令账号，此时口令登录会失败，直到管理员设置口令。自助修改密码或重置密码会撤销该身份下所有关联账号的旧会话与刷新令牌；停用/归档主账号会自动转移到最早的、有口令的 active 关联账号（其次才是无口令账号）。
- 管理员为任一关联账号设置新口令使用 `POST /admin/v1/users/{userID}/password`，请求体为 `{"password":"..."}`，需要 `identity.user.modify`（服务凭据可操作任意租户）。服务端只更新该身份的凭据主账号，撤销所有关联账号的会话与刷新令牌，并在审计 `identity.password.admin_reset` 中同时记录目标账号与 `credential_user_id`；不会写入目标租户账号自己的哈希。
- 通行密钥只有在断言完成用户验证（UV，AMR 含 `mfa`）时才满足租户的多因素策略；未经 UV 的断言仍可登录，但不能通过需要 MFA 的授权或控制台写入检查。通行密钥登录同样记录设备与地理位置观测，并参与 `new_device`、`geo_anomaly` 触发。WebAuthn user handle 固定为凭据主账号，因此在关联账号（包括其他租户）登录时仍能验证既有注册；会话随后属于目标租户账号。
- GitHub、QQ、微信与通用 OIDC 的外部账号绑定以 `(tenant_id, provider, subject)` 为键。同一外部身份在不同租户中分别解析、分别绑定，不会把一个租户的账号带入另一个租户；已验证邮箱的合并同样只在当前登录请求所属租户内查找。
- 控制台的权限、用户状态、策略、OIDC 客户端与租户设置等写入在评估租户/角色策略时会同时置位 `sensitive_operation` 触发；命中该触发的会话必须完成用户验证的多因素认证。
- 账号服务器对 HTTPS 签发者发送 HSTS，并统一发送 `X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`、`Referrer-Policy: no-referrer` 与保守的 `Permissions-Policy`；页面级 CSP 保持不变。

## 数据保留

- 审计日志保留期由 `ATRIUM_AUDIT_RETENTION` 配置，默认 365 天，设为 `0` 表示永久保留。守护任务每 5 分钟删除超过保留期的记录，并在 `audit_prune_anchor` 中保存最后一条被删除记录的序号与哈希；剩余审计链从该锚点继续校验。
- 审计表对 `UPDATE` 与普通 `DELETE` 仍由触发器拒绝。保留期清理仅允许按时间前缀删除：PostgreSQL 在同一事务内设置事务级 `atrium.audit_prune=on`，libSQL 在同一事务内写入 `audit_prune_permit` 许可行；两者都在事务提交后清除，普通业务连接不能使用这些标记绕过触发器。
- 合规要求覆盖完整历史时，必须在清理前导出审计记录；被删除前缀无法再从数据库恢复。
- 归档账号在 `ATRIUM_ARCHIVE_PURGE_AFTER`（默认 90 天）后被匿名化：用户名与邮箱替换为不可反查值，口令置为不可验证明文，其他个人资料清空。审计日志中指向该账号的记录保持可读。
- `archive_message` 与 `archive_attachment` 共用 `ATRIUM_ARCHIVE_MESSAGE_RETENTION` 保留期，默认 `0` 表示永久保留。守护任务每 5 分钟按 `sent_at` 和 `id` 分批删除超过保留期的消息与附件字节（每批 500 条），并分别记录删除总数与截止时间；该任务只删除归档消息与附件，不删除审计日志。归档内容被删除后无法从数据库恢复，需要更长历史时必须在删除前导出。
- 租户法律保留由 `archive_legal_hold` 记录。启用后守护任务同时跳过该租户的归档消息与附件清理，直到显式解除；启用与解除都要求提供原因并写入审计。管理接口为 `GET|PUT /admin/v1/archive/legal-hold?tenant_id=<uuid>`，服务凭据可操作任意租户，租户管理员只能操作本租户并需要 `archive.legal_hold.manage` 权限。请求体为 `{"enabled":true|false,"reason":"..."}`。租户管理员也可在控制台 `/console/archive` 查看当前状态并启用或解除，页面复用控制台 CSRF、多因素与审计流程。
- 过期授权请求、授权码、刷新令牌与 WebAuthn 会话由守护任务定期清理。

## 端到端加密策略语义

`e2ee_policy` 取值为 `required`、`allowed`、`forbidden`，租户默认值与空间覆盖共存，空间覆盖优先。

- 创建房间时读取策略：`required` 必定写入 `m.room.encryption`；`allowed` 由创建请求决定；`forbidden` 拒绝加密房间。
- 策略收紧不修改存量房间。既有加密房间继续以密文收发，`m.room.encryption` 保持原状；策略变更事件记录作用域、旧值、新值与生效时间，是解释某条消息为何密文的权威依据。
- 加密算法限定为 `m.megolm.v1.aes-sha2`。

组织可审计路径通过在加密房间中部署受控的无头客户端实现，其密钥归组织所有。该组件的部署与密钥托管按组织运维流程执行。

## 分布式部署

- 所有应用节点使用同一份 `secrets/oidc-keys`、同一个 `ATRIUM_FIELD_KEY` 与 `ATRIUM_ADMIN_TOKEN_SHA256`；密钥不一致会导致验签失败与多因素材料不可解密。
- 数据库是共享状态的核心：PostgreSQL 使用受管主备或自建主备承担故障切换；多节点也可共享远程 Turso/libSQL，由数据库端协调写事务与租约；本地 libSQL 文件仅支持单节点。连接池上限按节点数量分摊，节点时钟保持一致。
- 前置负载均衡器时，把其网段写入 `ATRIUM_TRUSTED_PROXIES`，否则来源地址与地理信息头不可信。
- 同步服务保持一个活动实例；并行实例依靠事件幂等键收敛，但会放大矩阵侧调用。
- 节点全部启用 NTP 并监控偏移；审计链校验与令牌时间判断都依赖一致的时钟。
- 指标按节点抓取并以 `instance` 区分，告警规则在聚合层去重。

## 归档参与者

归档参与者的设备密钥与 SQLite 状态存储位于 `ATRIUM_ARCHIVER_STORE_PATH`，存储口令由 `ATRIUM_ARCHIVER_STORE_PASSPHRASE` 注入，二者必须一并备份：丢失任一者都无法恢复已接收的 Megolm 会话。

访问令牌由运维为该账号单独签发，只授予加入加密房间与读取自身同步流所需权限。归档实例以普通成员身份工作，设备被移除后需要重新登录并重新接收房间密钥。

检索接口要求 `Authorization: Bearer <ATRIUM_ARCHIVER_API_TOKEN>`，每次检索先向账号服务器写入 `archive.search` 审计记录，写入失败时返回 502 且不返回内容。检索优先使用 `archive_message.search_vector` 的全文索引：PostgreSQL 使用 GIN 索引与 `websearch_to_tsquery('simple', ...)`，同时保留 `body ILIKE` 子串回退以覆盖中文等不被 simple 分词器拆分的文本；libSQL 的 `search_vector` 为小写正文生成列与普通索引，检索使用大小写无关的标记匹配与正文子串匹配。空查询不添加过滤条件，结果仍按 `limit` 限制在 1 到 500 条。跨大时间范围的关键词检索应配合 `from`、`to` 与 `room_id` 收窄。

图片、音频、视频与文件消息在归档正文之外下载并用同一设备密钥解密，字节写入 `archive_attachment`；下载失败、超过 100 MiB、5 分钟未完成或解密失败时写入 `status=failed` 与错误原因，不保存外部 URL 作为替代。读取接口 `GET /archive/attachment/{event_id}` 同样要求 Bearer 令牌，按归档租户隔离，并在返回字节前写入 `archive.attachment.read` 审计；失败记录返回 409，不返回内容。附件与正文共享保留期截止时间和法律保留判定；处于法律保留的租户在解除前不会删除消息或附件。

归档范围从参与者加入房间那一刻开始。加入之前的消息因缺少当时的会话密钥无法解密，这是 Megolm 的设计约束；若机构要求覆盖建群前的历史，需要启用服务端密钥备份并由成员客户端回填。

## 账号服务器指标

`identityd` 在 `/metrics` 暴露独立注册表的 Prometheus 指标，默认不可用。必须设置 `ATRIUM_METRICS_TOKEN_SHA256`（抓取令牌的 sha256 十六进制摘要），抓取时携带 `Authorization: Bearer <令牌>`；未设置时该路径返回 404，不提供匿名或公网访问。令牌缺失或错误返回 401。指标包含账号活动摘要，不应公开。

```bash
curl -H "Authorization: Bearer $ATRIUM_METRICS_TOKEN" https://id.example.com/metrics
```

| 指标 | 含义 |
|---|---|
| `atrium_account_http_requests_total` | 请求计数，按方法、路由模式与状态码分组 |
| `atrium_account_http_request_duration_seconds` | 请求耗时，按方法、路由模式与状态码分组 |
| `atrium_account_login_total` | 登录结果：`success`、`invalid_credentials`、`mfa_failure`、`denied` |
| `atrium_account_tokens_total` | 令牌事件：`issued`、`refreshed`、`refresh_reuse`、`code_replay` |
| `atrium_account_database_up` | 最近一次数据库探测结果，1 为可达 |

路由标签取自 chi 注册的路由模式（例如 `/admin/v1/users/{userID}`），未匹配请求统一记为 `unmatched`，不会导出原始路径、用户名或其他无界值。

## 同步监控

`syncsd` 暴露以下指标：

| 指标 | 含义 | 告警阈值 |
|---|---|---|
| `atrium_sync_backlog` | 未处理变更事件数量 | 持续 5 分钟大于 500 |
| `atrium_sync_last_success_timestamp_seconds` | 最近成功处理时间 | 滞后超过 300 秒 |
| `atrium_sync_failures_total` | 处理失败累计 | 5 分钟内出现增长 |
| `atrium_sync_dead_letters_total` | 按事件类型与处理器分组的死信计数 | 5 分钟内出现增长 |
| `atrium_sync_events_total` | 按类型与结果的事件计数 | 用于容量与异常分析 |

单条变更事件的应用受 `ATRIUM_SYNC_EVENT_TIMEOUT`（默认 30 秒）约束。超时或处理失败时，同步服务把事件序号、事件标识、类型、处理器、错误文本、尝试次数与首次/最近失败时间写入 `matrix_dead_letter`，消费游标停在该事件之前，不会跳过事件。服务按指数退避重试同一事件；每次重试增加 `attempts` 并更新 `last_failed_at`。

死信查询为 `GET /admin/v1/sync/dead-letters?after=<id>&limit=100`（服务凭据可加 `tenant_id`，租户管理员按自身租户过滤），返回 `dead_letters` 与 `next_cursor`。运维确认根因后可以重放或清除：

- `POST /admin/v1/sync/dead-letters/{id}/replay` 把同步消费游标回退到该事件之前（如果游标已经更早则保持不动），删除死信行并写入审计。`syncsd` 下一次拉取会重新处理该事件及之后的事件；已应用事件依靠 `matrix_applied_event` 保持幂等，不会重复产生副作用。
- `POST /admin/v1/sync/dead-letters/replay` 接受 `{"ids":[...]}`，一次回退到所选事件的最小序号，按事件序号顺序删除并逐条审计。任一条不存在、删除失败或审计失败都会回滚整个请求。单次上限由 `ATRIUM_SYNC_REPLAY_BATCH_LIMIT` 配置（默认 100，范围 1..1000）；超过上限或包含重复标识时返回本地化 400 并整体拒绝，不会静默去重或部分执行。
- `DELETE /admin/v1/sync/dead-letters/{id}` 只清除记录，不回退游标；用于确认事件已经成功或决定永久忽略。
- 重放与清除都需要服务凭据或 `sync.dead_letter.manage` 权限，租户管理员只能操作本租户。

`syncsd` 的每次 `Drain` 与重放/清除共用数据库运行锁：PostgreSQL 使用咨询锁，libSQL 使用 `runtime_lock` 中的租约行。`syncsd` 获取不到锁时跳过本轮并按轮询间隔重试；管理请求会等待当前批次结束，若请求超时则返回 `409 sync_busy`。该锁把原有的“单一活动实例”约束落实为跨进程互斥，但多实例同时消费仍会放大 Matrix 调用，生产环境应只运行一个活动 `syncsd`。

规则见 `deploy/prometheus/alerts.yaml`。告警通道同时覆盖认证侧的安全信号（暴力破解、凭证填充、多因素失败、异地登录），由账号服务器投递：

- Webhook：`ATRIUM_ALERT_WEBHOOK_URL`，请求体为 JSON，使用 `ATRIUM_ALERT_WEBHOOK_SECRET` 以 HMAC-SHA256 签名。
- 邮件：配置 `ATRIUM_SMTP_HOST`、`ATRIUM_SMTP_PORT`、`ATRIUM_SMTP_TLS`（`starttls`、`tls`、`plain`）、`ATRIUM_SMTP_USERNAME`、`ATRIUM_SMTP_PASSWORD`、`ATRIUM_SMTP_FROM`、`ATRIUM_SMTP_TO`。`plain` 模式禁止携带用户名，避免明文口令。
- 邮件正文为纯文本，包含信号类型、账号、来源地址、国家、计数与时间。邮件投递失败写入服务日志，不阻断登录；Webhook 投递失败仍按既有路径返回错误。
- 告警通道只用于安全信号，不替代工单或账号恢复流程。

## 数据库连接

`ATRIUM_DATABASE_URL` 的协议决定后端，归档参与者使用等价的 `ATRIUM_ARCHIVER_DATABASE_URL` 与 `ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN`：

- `postgres://`、`postgresql://`：PostgreSQL，支持 libpq 参数。连接池规模由 `pool_max_conns` 控制，默认跟随 CPU 数量，生产环境按实例数与数据库上限显式设定。
- `libsql://<主机>`：远程 Turso/libSQL，必须设置 `ATRIUM_DATABASE_AUTH_TOKEN`；地址不能携带查询参数。令牌也可由秘密提供者按逻辑键 `database_auth_token` 提供。多节点部署应保持节点时钟同步，消费锁租约为 30 秒、续期间隔为 10 秒。
- `file:<路径>` 或本地绝对/相对路径：本地 libSQL/SQLite 文件，自动启用外键、WAL 与 5 秒忙等待。Docker 部署中文件必须位于持久化命名卷 `atrium-data` 的 `/var/lib/atrium` 目录下（例如 `file:/var/lib/atrium/atrium.db`）；`permissions` 服务在启动前把该卷递归归属为 `65532:65532`。原生部署应使用服务账号可读写的绝对路径。

本地 libSQL 为单写者模型，事务以 `BEGIN IMMEDIATE` 开始并持有写锁，长事务会阻塞其他写入；应用层应保持事务短小。本地文件部署只支持单节点，且不能让多个指向不同路径的进程同时初始化同一份文件的结构；多节点共享状态应选择 PostgreSQL 或远程 Turso/libSQL。

经过 PgBouncer 事务池连接 PostgreSQL 时，必须追加 `default_query_exec_mode=simple_protocol`（或为连接设置 `statement_cache_capacity=0`），否则预处理语句名在共用后端时冲突，表现为 `prepared statement ... already exists`。

数据库结构以 `schema/postgres.sql` 与 `schema/libsql.sql` 的最新结构为唯一事实来源。`identityd serve`、`identityd bootstrap`、`syncsd` 与安装流程会自动调用结构对账：空数据库应用完整结构；已有数据库按实际状态自动补齐缺失表、可空或带默认值的列、索引、触发器、PostgreSQL 函数与幂等种子行，并保留现有数据；定义变化的触发器与 PostgreSQL 函数会自动重建。破坏性差异包括多余列、类型或可空性/默认值/生成列变化、约束差异、索引定义变化或多余索引、多余或已移除触发器；这些情况会返回 `store.ErrSchemaConflict` 与具体人工操作清单，不修改数据库对象或结构指纹。系统不提供破坏性自动执行开关；`identityd schema plan` 用于只读诊断并在存在人工操作项时返回非零，`identityd schema apply` 仅执行安全增量。两种后端的完整语义差异见 [`database.md`](database.md)。

## 备份与恢复

单机部署的备份脚本 `deploy/backup.sh` 同时导出数据库、密钥目录与归档参与者状态。三者必须来自同一时间点：缺少字段密钥则多因素认证材料不可解密，缺少归档状态则已接收的会话密钥丢失。

数据库产物按 `ATRIUM_DATABASE_URL` 协议区分：

- PostgreSQL：继续使用 `pg_dump`，产物为 `database.sql.gz`，恢复时删除并重建 `public` 模式后由 `psql` 导入。
- 本地 libSQL：Docker 部署在停止 `identityd`、`syncsd` 与 `archiver` 后打包数据库文件及其 `-wal`/`-shm`，产物为 `database.db.tar.gz`，备份结束后按原状态重启服务；原生 Linux 部署优先使用 `sqlite3 .backup` 生成一致的 `database.db.gz`，缺少 `sqlite3` 时停止服务后生成 `database.db.tar.gz`；Windows 部署优先使用 `sqlite3`（`database.db.gz`），否则停止服务后打包 `database.db.tar.gz`。恢复脚本按同样后端与产物名恢复，并清除旧的 WAL/SHM 文件、恢复属主与权限。
- 远程 `libsql://`（Turso）：数据库备份、恢复与时间点恢复由 Turso 统一管理，本地脚本不提供回退或伪造导出。脚本会输出中文说明并以非零状态退出；请使用 Turso 控制台、计划备份或 `turso db dump` 处理数据库，再单独备份 `deploy/secrets`（或原生配置目录）与归档状态。

恢复顺序为停止服务、还原密钥与归档目录、恢复数据库、启动服务。恢复后执行审计链校验：`GET /admin/v1/audit/verify` 按窗口复核哈希链。备份归档必须加密存放，因为其中含签名私钥与字段密钥。本地 libSQL 的 `database.db.tar.gz`/`database.db.gz` 含完整数据库内容，同样按敏感文件保管。

脚本：

| 场景 | 备份 | 恢复 | 卸载 |
|---|---|---|---|
| Linux systemd | `backup-native.sh` | `restore-native.sh <目录> [--yes]` | `uninstall-service.sh [--purge]` |
| Windows 服务 | `backup-native.ps1` | `restore-native.ps1 -Backup <目录>` | `uninstall-service.ps1 [-Purge]` |
| Docker Compose | `backup.sh` | `restore.sh <目录> [--yes] [--no-start]` | `docker compose down` 后按需删除卷 |

原生备份包含 `etc/atrium` 与 `var/lib/atrium`，Windows 包含 `Program Files\Atrium\data`；恢复脚本会重建 ACL/属主并重启服务。实际演练至少每季度一次。

## 升级与回滚

最新结构以 `schema/postgres.sql` 与 `schema/libsql.sql` 为准。启动路径和安装流程会自动执行安全增量对账；`identityd schema plan` 可只读诊断当前差异与人工操作项，`identityd schema apply` 仅执行安全增量。破坏性差异不会被自动应用，也不存在破坏性自动执行开关。

Docker Compose 的安全路径：

```bash
cd deploy
./upgrade.sh snapshot          # 导出数据库/密钥/归档，记录镜像与 git 版本，生成 SHA256SUMS
./upgrade.sh apply --yes       # 快照、构建镜像、schema plan、停止服务、schema apply、启动
./upgrade.sh rollback <目录>   # 校验快照，恢复数据库/密钥/归档并保持服务停止
```

`upgrade.sh apply` 在构建镜像后先运行 `identityd schema plan`；计划要求人工操作时立即失败，不停止现有服务，也不修改数据库。计划通过后停止 `identityd` 与 `syncsd`，使用新镜像执行 `identityd schema apply`，成功后才启动新服务；启动路径还会再次自动对账。若 `schema apply` 或启动失败，服务保持停止，数据库不会执行破坏性修改，安全增量在事务内整体回滚；请按错误清单在维护窗口显式处理，或使用 `./upgrade.sh rollback <目录>` 恢复快照。`apply` 在任何步骤失败都会保留快照路径。`rollback` 只恢复升级前的数据、配置与密钥，不会把新二进制重新指向恢复前的数据库；恢复后必须部署快照 `revision.txt` 对应的二进制或镜像，再启动服务并核对启动日志与健康检查。

`upgrade.sh` 根据 `ATRIUM_DATABASE_URL` 决定是否启动 `compose.postgres.yaml` 的 `postgres` 服务与服务等待。PostgreSQL 内置部署由脚本直接快照；外部托管 PostgreSQL 与远程 Turso 不由脚本创建数据库服务：外部 PostgreSQL 的数据库快照应由云厂商或 `pg_dump` 完成，远程 Turso 由 Turso 托管备份，`upgrade.sh snapshot`/`apply` 会明确拒绝并停止，需要先在 Turso 侧完成快照与恢复准备。本地 libSQL 部署的快照包含数据库文件与 WAL/SHM（Docker）或 sqlite3 在线备份（原生），完成同样的“先验证、再恢复”流程，并把快照时间与镜像版本一起记录；恢复后同样先部署与快照匹配的二进制。`deploy/distributed.md` 的多节点部署不会自动执行本脚本。

原生部署升级流程：`backup-native.sh` → 部署新二进制 → 启动服务（自动执行安全对账）；对账提示人工操作时按清单在维护窗口处理。恢复流程：停止服务 → 部署与快照匹配的二进制 → `restore-native.sh <目录> --yes` → 启动 → 核对启动日志与健康检查。Windows 升级与恢复使用 `backup-native.ps1`/`restore-native.ps1 -Backup <目录>`。Linux 备份脚本会校验 gzip/tar 并生成 `SHA256SUMS`，恢复脚本在删除 schema 或覆盖本地数据库文件前再次校验；Windows 脚本校验归档可读性与数据库产物非空，恢复前同样完成校验。

能回滚与不能回滚的边界：

- 能回滚：整个数据库、密钥目录与归档参与者在快照时刻的一致状态；应用二进制与配置版本（配置另有 `.bak` 回滚）。
- 不能回滚：快照之后新写入的数据（恢复会丢失）、已轮换并移除的字段密钥（旧 TOTP 材料仍不可解密）、Matrix/MAS 层数据（由 `deploy/matrix` 独立编排与备份）。破坏性结构变更不在自动对账范围内；如已在维护窗口人工执行，只能通过快照恢复整个数据库，不能单独回滚某条结构语句。
- 回滚后不要保留新版本写入的数据副本，也不要让新二进制连接恢复前的数据库；数据库与二进制必须成对恢复。

## 配置回滚与日志

- 管理控制台“安装配置”保存前会把上一版写入 `atrium.env.bak`；页面提供“回滚上一版配置”，回滚后服务自动重启。
- 日志轮转：Linux 安装脚本写入 `/etc/logrotate.d/atrium`（每日、保留 14 份、压缩）；Windows 与原生进程日志超过 20 MiB 时轮转为 `.log.1`。systemd/Windows 服务日志仍以服务管理器为准。
- 卸载默认保留数据；`--purge`/`-Purge` 删除程序、配置、密钥、归档与系统用户。

安全检测状态位于 `detect_counter`、`detect_device` 与 `detect_location`，随数据库一同备份；过期计数与半年前的设备标记由守护任务清理，不需要额外的缓存服务。
