# 架构

## 目标与边界

账号服务器是权威身份源：凭证、多因素认证、授权、目录、策略与审计全部在此产生。Matrix 负责消息与会话，同步服务把账号服务器的状态单向投影到 Matrix，任何方向都不允许 Matrix 侧反过来修改身份数据。用户只使用组织账号登录，Matrix 专有概念不出现在登录与账号管理界面。

## 配置分层

环境变量只用于进程引导与部署集成，包括数据库连接、监听地址、签发者、TLS 与 SAML 材料、签名密钥、字段加密密钥、令牌摘要、秘密提供者、日志、安装界面与 Matrix 控制面。普通运行时策略保存在数据库 `app_setting` 中，由管理控制台“应用配置”维护，包括邮件、Matrix 集成、第三方登录、口令与会话策略、令牌生命周期、速率限制、WebAuthn、注册租户、默认语言、审计保留、归档保留、同步参数与告警。

优先级为代码默认值 < 数据库设置。首次启动时目录中缺失且环境变量非空的项会被补种一次以兼容旧部署；之后环境变量不再参与运行时配置，保存设置也不会修改进程环境。`identityd` 与 `syncsd` 都在打开数据库后读取同一快照，`syncsd` 因此不依赖 TLS 与签发者配置。

## 部署拓扑

```mermaid
graph LR
  subgraph 客户端
    Browser[浏览器与自助服务]
    Console[浏览器管理控制台]
    MClient[Matrix 客户端]
  end
  subgraph 应用节点 1..N
    ID[identityd 账号服务器]
    SYNC[syncsd 同步服务]
    ARCH[archiver 归档参与者]
  end
  subgraph 数据与消息
    DB[(中心数据库<br/>PostgreSQL 或 libSQL/Turso)]
    HS[Synapse 消息服务]
    MAS[MAS 认证桥接]
  end
  Browser -->|OIDC 授权码与 PKCE| ID
  Console -->|同源会话| ID
  MClient -->|OIDC 委托登录| MAS
  MAS -->|授权码流程| ID
  MAS -->|Matrix 会话| HS
  ID --> DB
  SYNC -->|拉取变更流| DB
  SYNC -->|应用服务 API| HS
  HS -->|应用服务回调| SYNC
  ID -->|后通道登出| MAS
  HS -->|加密房间同步| ARCH
  ARCH -->|归档写入| DB
  ARCH -->|读取审计| ID
  ID -->|Webhook 告警| Alert[告警通道]
```

管理控制台由 identityd 直接渲染，与服务端共用会话与权限判定，不引入独立前端构建链。页面模板、样式与脚本位于 `internal/identity/console`，通过 `embed` 打包进服务二进制；控制台代码只负责展示，权限与业务判断留在服务端。跨租户平台身份目录在“平台身份”（`/console/platform/identities`）页展示，复用管理 API 的目录与成员关系操作，并提供前后翻页、批量状态、带审计的 CSV 导出与合并影响预览。Windows 与 Linux 都支持原生服务部署：Linux 使用 systemd 单元，Windows 使用服务管理器。服务首次启动时缺少配置，由 identityd 自身在回环 8090 提供安装向导，完成后同一进程转入账号服务器；中心数据库（PostgreSQL 或 libSQL/Turso）与 Matrix homeserver 独立部署：

```mermaid
graph LR
  Browser[浏览器、管理控制台] --> ID[identityd 原生服务]
  ID --> DB[(中心数据库)]
  SYNC[syncsd 原生服务] --> DB
  SYNC -->|应用服务 API| HS[Synapse Linux]
  MAS[MAS] -->|OIDC| ID
  HS -->|应用服务回调| SYNC
```

默认形态是一台服务器承载全部组件与数据库；同一套编排去掉内置数据库即可拆分为多节点：应用服务无状态，会话、令牌、变更游标、审计头与安全检测状态全部位于中心数据库（PostgreSQL 或 libSQL/Turso），追加节点即分担负载。数据库的可用性由所选部署方式决定，单机没有高可用承诺，分布式使用受管 PostgreSQL 主备、自建主备或远程 Turso/libSQL；本地 libSQL 文件部署为单节点形态。两种后端的配置、最新结构自动对账、安全增量与破坏性差异快速失败规则以及行为差异见 [`database.md`](database.md)。

节点之间不共享内存，也不需要广播：审计链头在 PostgreSQL 上由行锁串行化，在 libSQL 上由写事务串行化；变更流游标单调递增，检测计数与设备基线在共享数据库中。签发密钥与字段密钥必须在所有节点保持一致，否则跨节点验签失败、多因素材料不可解密。

## 授权码登录时序

```mermaid
sequenceDiagram
  participant U as 用户浏览器
  participant C as 下游客户端
  participant ID as identityd
  participant DB as 中心数据库
  U->>C: 打开应用
  C->>ID: /authorize client_id redirect_uri PKCE S256
  ID->>DB: 载入客户端与租户，写入授权请求
  ID-->>U: 302 /login?rid=...
  U->>ID: POST /login 账号 口令 动态验证码
  ID->>DB: 校验口令，评估多因素策略，创建会话
  ID-->>U: 302 redirect_uri?code=...&state=...
  U->>C: 携带授权码回调
  C->>ID: /token authorization_code code_verifier
  ID->>DB: 原子消费授权码，校验 PKCE
  ID-->>C: access_token id_token refresh_token
```

授权码单次使用：重复提交触发该授权码所绑定会话与刷新令牌族的撤销，并写入审计事件。刷新令牌每次使用后轮换，旧值再次出现即判定重用并撤销整个令牌族。

## 变更流与 Matrix 同步

```mermaid
flowchart TD
  A[管理接口或自助服务] -->|同一事务| B[业务状态]
  B --> C[审计链追加]
  A --> D[变更事件追加 seq]
  D --> E[(domain_event)]
  E --> F[syncsd 按游标拉取]
  F --> G{事件类型}
  G -->|user.created| H[应用服务创建用户并回写映射]
  G -->|user.disabled| I[停用 Matrix 账号]
  G -->|role 或组成员变更| J[重算空间 power_levels]
  G -->|space.created| K[创建房间并按策略写入加密状态]
  H --> L[(matrix_applied_event)]
  I --> L
  J --> L
  K --> L
  L --> M[推进消费游标]
```

每个事件在成功后写入 `matrix_applied_event(event_id, handler)`；重复投递在此处短路。Matrix 侧调用本身收敛：注册遇到已存在账号视为成功，状态事件写入相同内容不产生差异，停用遇到不存在账号视为已完成，房间创建先按确定性别名解析已有房间。

## 归档参与者

组织可审计路径由一个独立的无头客户端执行。它以普通成员身份加入每一个加密房间，用自己的设备密钥解密 Megolm 会话，把消息正文写入 `archive_message`。它不持有服务端后门，也不修改房间状态：加入、退出与读取全部是标准客户端行为。

```mermaid
sequenceDiagram
  participant SYNC as syncsd
  participant HS as 消息服务
  participant AR as archiver
  participant PG as 中心数据库
  participant ID as identityd
  SYNC->>HS: 邀请归档参与者进入加密房间
  HS-->>AR: 邀请事件
  AR->>HS: 加入房间并同步
  HS-->>AR: 房间密钥与密文事件
  AR->>PG: 解密后写入归档表
  Note over AR: 检索请求到达
  AR->>ID: 写入 archive.search 审计记录
  ID-->>AR: 审计序号
  AR-->>AR: 返回检索结果
```

归档实例按租户部署：检索接口固定使用配置中的 `tenant_id`，跨租户查询在数据层被条件约束。归档内容的读取必须先写入中心审计链，审计通道不可用时接口拒绝返回内容。

## 标识

新建记录的 UUID 由 `internal/platform/id` 使用 UUIDv7 生成：前 48 位是毫秒时间戳，其余位保持随机性。新主键近似按时间追加，降低 B 树索引随机写入与页分裂。UUIDv7 中的时间戳只用于排序，业务时间仍以数据库中的 `created_at` 等字段为准。

## 数据模型

```mermaid
erDiagram
  app_tenant ||--o{ app_user : contains
  app_tenant ||--o{ org_unit : contains
  org_unit ||--o{ membership : groups
  app_user ||--o{ membership : belongs
  app_tenant ||--o{ user_group : contains
  user_group ||--o{ group_member : contains
  iam_role ||--o{ role_permission : grants
  iam_role ||--o{ role_binding : bound
  app_user ||--o{ role_binding : subject
  app_tenant ||--o{ oidc_client : registers
  auth_session ||--o{ refresh_token : derives
  app_user ||--o{ auth_session : owns
  app_user ||--o{ mfa_totp : enrolls
  app_user ||--o{ webauthn_credential : enrolls
  app_tenant ||--o{ collaboration_space : owns
  collaboration_space ||--o{ space_binding : maps
  app_tenant ||--o{ audit_log : records
  app_tenant ||--o{ domain_event : publishes
  platform_identity ||--o{ platform_identity_member : correlates
  app_tenant ||--o{ platform_identity_member : owns
  app_user ||--o{ platform_identity_member : links
  app_tenant ||--o{ scim_token : issues
```

## 安全设计

- 口令：Argon2id（64 MiB、三轮、四并行），PHC 字符串存储；策略校验包含长度、字符类别、账号属性包含、历史重用、泄露库比对与内置弱口令表。泄露库不可达时拒绝修改口令。
- 多因素：TOTP 使用 RFC 6238 与三十年步长，拒绝重复步长；恢复码单次使用；WebAuthn 注册与断言由 `go-webauthn` 完成，私钥不离开验证器。
- 令牌：访问令牌 RS256 或 ES256 签名，携带 `sid`、`tenant_id`、`platform_id`、`scope`、`amr`、`acr` 与 `e2ee`；ID 令牌受众为客户端标识，并默认携带授权视图 `roles`、`groups`、`org_units` 与 `permissions`。发现文档不发布 `none`。
- 会话：浏览器会话标识由 HMAC 签名，空闲与绝对双时限；撤销会同步撤销刷新令牌并触发后通道登出。
- 审计：字段按长度前缀编码后哈希，链接到前一条记录的哈希；数据库触发器阻止更新与删除。
- 密钥：签名密钥从文件目录加载，目录内全部密钥进入 JWKS，最新修改时间者签名；字段密钥来自环境或密钥管理注入，不落盘。

## 扩展性

授权请求、授权码、刷新令牌与消费游标均为共享状态；服务进程不持有跨请求内存。变更流以单调序列暴露游标，消费端可以无遗漏追赶，积压深度与最近成功时间导出为指标。


## 浏览器客户端

Token、UserInfo、Revocation 与 Introspection 端点支持跨域请求，但只对 “应用配置”中的跨域来源 中精确列出的来源开放。浏览器公共客户端必须使用 PKCE，且不能保存客户端密钥。生产环境应把单页应用的回调与 API 网关地址加入该白名单，不允通配符来源。


## OIDC 授权声明

ID 令牌与 `/userinfo` 在标准 OpenID Connect 声明之外，按 “应用配置”中的授权声明模式 策略携带当前账号的授权视图。默认的 `always` 模式无需额外的 `authorization` scope：只要请求在 `openid` 范围内（ID 令牌本身要求 `openid`，`/userinfo` 同样要求），四组声明就会出现。集合可能为空，但总会序列化为数组，客户端不应把“声明缺失”当作约定。

| 声明 | 类型 | 内容 | 排序 |
| --- | --- | --- | --- |
| `roles` | `string[]` | 有效角色标识（`iam_role.key`） | 字节序升序 |
| `groups` | `string[]` | 用户组标识（`user_group.key`） | 字节序升序 |
| `org_units` | `string[]` | 组织单元路径（`org_unit.path`） | 字节序升序 |
| `permissions` | `string[]` | 租户范围内的有效权限标识 | 字节序升序 |

服务端只使用令牌中的 `sub` 与 `tenant_id` 查询，不读取客户端提交的身份字段；角色、用户组与组织节点还会再次按租户过滤。授权码与刷新令牌签发走同一路径，因此两条流程产出相同的声明。声明在每次签发或刷新时重新计算，角色与权限变更会在下一次签发后生效；已签发令牌不会即时失效。`/userinfo` 还会拒绝 `tenant_id` 与账号或其会话租户不一致的访问令牌，避免返回当前租户的视图。

### 声明暴露策略

“应用配置”中的授权声明模式 控制声明是否附加，默认 `always`，保持所有下游无需改动即可获得授权视图。

- `always`：只要签发 ID 令牌（`openid` scope）或调用 `/userinfo`，四组声明总是存在；空集合序列化为 `[]`，字段形状稳定。
- `scope`：只有授权的 scope 集合包含 `authorization` 时才附加声明；未请求时不出现这四个字段（而不是空数组），标准声明不受影响。客户端必须先把 `authorization` 注册到自己的 `scopes`，用户在同意页批准该 scope，授权码请求携带它。刷新令牌不重新协商 scope，而是沿用签发时保存的集合，因此轮换后的门控结果保持一致。

切换模式不会改变已签发的令牌；需要在下次签发或刷新后生效。大型组织应优先使用 `scope` 模式，避免 ID 令牌膨胀。

这些声明会明显增大 ID 令牌（组织路径与权限较多时可达数 KiB），下游应避免把令牌放进 URL 或日志。下游应用可以直接用声明做路由与界面授权，高风险操作仍应回到服务端校验。


## 平台身份目录

`platform_identity` 是跨租户的持久人员目录，`platform_identity_member` 把一个 `(tenant_id, user_id)` 账号关联到该目录。邮箱以 `lower(btrim(email))` 归一化。活跃行（`status <> 'merged'`）的归一化邮箱**不唯一**：`verified`（默认）与 `manual` 策略下未验证或未关联的账号各有占位目录行，同一邮箱可以对应多行，直到验证合并或人工合并收敛；普通查找索引仍保证按邮箱查询高效。

所有创建账号的路径（平台与租户管理、自助注册、bootstrap、JML、外部身份）都在创建事务内建立目录关联，行为由 “应用配置”中的平台身份邮箱关联策略 决定：`all` 始终按邮箱复用或创建；`verified`（默认）仅在 `app_user.email_verified_at` 非空时按邮箱复用，否则创建 `unverified` 占位行；`manual` 始终创建独立行。任何路径都不会留下无目录身份的可用账号。关联后服务端调用 `EnsurePlatformCredentialUser`：每个平台身份只有一个凭据主账号（`platform_identity.credential_user_id`），默认是最早的 active 关联账号。自助验证邮箱会标记 `email_verified_at`，并在 `verified` 策略下把私有占位行安全合并到该邮箱的既有目录行，共享行只重指向当前账号；`platform.identity.email.confirmed` 记录审计。修改邮箱会清空验证时间：`all` 仍按“无其他占用且活跃成员一致”推进规范邮箱，`verified` 需重新验证，`manual` 不自动推进。归档账号只保留成员关系，不删除目录行。账号归属租户变更时通过 `app_user.tenant_id` 触发器同步成员关系的 `tenant_id`。

管理 API 位于 `/platform/v1`，要求服务管理令牌或平台权限 `platform.identity.read` / `platform.identity.manage`，租户管理员的租户权限目录不包含这两个键。单个身份端点只返回 `PlatformIdentity`，成员关系通过 `/memberships` 子资源读取。成员关系响应按平台契约联表返回 `tenant_slug`、`tenant_name`、`username`、`email` 与租户账号状态 `user_status`（不是平台状态）；POST 新建返回 `201` 与完整成员关系，重复的同一关联幂等返回 `200` 与既有成员关系，另一目录行占用该账号时返回 `409 membership_exists`；DELETE 成功返回 `204`，不存在返回 `404`。列表 `limit` 为 1..100、默认 50；游标是本服务生成的目录 UUID，不透明且不含租户，`next_cursor` 为 `null` 表示结束，非法游标返回 `400 invalid_cursor`。状态切换与合并都返回完整的 `PlatformIdentity`；同一合并重放幂等返回目标身份。合并把源成员关系迁入目标（目标优先、冲突计数回报），源行标记 `merged` 并保留 `merged_into`。

停用目录行在同一事务内撤销所有关联账号的未撤销会话与 refresh token，阻塞新的令牌签发，并让既有 access token 在 `/introspect`、`/userinfo` 与所有会话认证接口上失效（按 `tenant_id` + `sub` 解析当前状态，不信任令牌中的 `platform_id` 快照）；它不会静默禁用租户账号或修改密码与 MFA，也不会删除凭证。重新激活只恢复签发，不恢复已撤销的会话，用户需重新登录。撤销计数写入审计与 `.suspended` 领域事件。所有写操作写入审计链，并以 `tenant_id = NULL` 发布 `platform.identity.linked`、`.unlinked`、`.suspended`、`.activated`、`.merged` 领域事件；同步消费者对未知平台事件按 `noop` 处理。

访问令牌、ID 令牌与 `/userinfo` 携带 `platform_id`，同一自然人在不同租户下保持一致；`sub` 仍是租户账号标识。账号没有可用目录关联或目录行被停用时，签发、自省、`/userinfo` 与会话接口显式失败，而不是省略或猜测声明；旧令牌缺少 `platform_id` 仍按 `sub` 解析当前目录状态。同一平台身份的关联账号共用凭据主账号的口令、密码历史、TOTP、WebAuthn、恢复码与锁定状态；登录解析目标租户账号后使用主账号因子，但会话、`sub`、角色、权限与账号状态仍属于目标租户账号。解除关联或停用主账号时按 `linked_at`、`user_id` 确定性转移到最早的 active 关联账号，没有则清空并在认证时显式失败，不会回退到无关的旧哈希。


## 账号生命周期

公开注册由管理控制台“应用配置”中的默认注册租户承载。新账号以 `pending` 状态创建，只有在一次性邮箱验证令牌被消费后才转为 `active` 并进入 Matrix 同步流。密码重置令牌只保存哈希，单次使用，重置成功后撤销该用户的全部会话与刷新令牌。验证与重置邮件通过配置的 SMTP 通道发送。

## SCIM 2.0 预配

每个租户拥有独立的 SCIM 2.0 命名空间 `/scim/v2/tenants/<slug>`。`scim_token` 保存租户、名称、SHA-256 令牌摘要、创建者、撤销时间与最近使用时间；明文令牌只在创建响应中出现一次。所有 SCIM 路由由 Bearer 中间件认证：先按摘要查找令牌并做常量时间比较，再解析路径租户，令牌租户必须与路径一致，租户必须为 `active`，会话 Cookie 不参与认证。未知或撤销令牌返回 `401`，跨租户与停用租户返回 `403`。

SCIM 只是租户目录的另一种写入通道：User 创建走 `Store.CreateUser`，更新走租户范围内的资料更新，`active=false` 与删除复用既有 `SetUserStatus`、`RevokeUserSessions`、`RevokeRefreshByUser` 生命周期函数；Group 直接映射 `user_group`、`group_member`。每次写入在同一事务中追加 `scim.user.*` / `scim.group.*` 审计（actor 为 `scim:<token-id>`）并发布既有领域事件。SCIM 更新邮箱会清空 `app_user.email_verified_at`，并按 “应用配置”中的平台身份邮箱关联策略 只对账号已有目录行做受限的主邮箱同步：`all` 在目标地址未被占用且其他活跃成员一致时跟随，`verified` 下新地址尚未验证因此不自动归并，`manual` 不移动；该通道不创建或合并平台身份，也不接受或返回口令、MFA 材料与会话。SCIM 令牌表位于 `schema/postgres.sql` 与 `schema/libsql.sql` 的当前结构中；发现、过滤、分页、PATCH 与限制详见 [`scim.md`](scim.md)。


## 外部身份提供者

外部登录按提供者独立配置：通用 OIDC、GitHub、QQ 与微信分别在管理控制台“应用配置”的“外部身份提供者”和“第三方登录”分组中维护。登录页按已配置项显示入口，回调地址分别为 `/upstream/oidc/callback`、`/upstream/github/callback`、`/upstream/qq/callback`、`/upstream/wechat/callback`。OIDC 回调校验 `nonce` 与 ID Token 签名；所有提供者都校验 `state`。只有 `email_verified` 为真的邮箱才会自动关联已有本地账号。QQ 与微信不返回邮箱，首次登录会创建使用外部标识占位邮箱的独立账号。外部身份与本地用户的关联存储在 `upstream_identity`。


## 租户品牌

租户可以在管理后台“品牌”页面设置品牌名称、品牌色、Logo 图片、支持邮箱与默认语言。登录页从当前授权请求所属租户读取这些字段，因此同一部署的不同租户拥有各自的登录品牌；OIDC issuer 仍由部署域名统一提供。品牌色必须是 `#rrggbb`，Logo 由管理页面上传，支持 PNG、JPEG、WebP 与 GIF；服务端按最长边 512 像素自动缩放并压缩，最终存储为不超过 256 KiB 的 data URI。

## 国际化

界面语言按以下顺序解析：请求参数 `?lang=`、`atrium_locale` Cookie、已登录账号的语言偏好、租户默认语言、浏览器 `Accept-Language`，最后使用“应用配置”中的默认语言；支持 `zh-CN` 与 `en-US`。账号在自助服务中设置的语言写入 `app_user.locale`，租户默认语言写入 `app_tenant.locale` 并在管理后台“品牌”页面维护；修改后同时写入 Cookie，未登录页与未设置偏好的账号使用租户默认语言。管理后台、登录页、自助服务、安装界面与交易邮件共用 `internal/platform/i18n` 的消息目录；模板通过 `T`、`Tf` 与 `TN` 输出本地化文本，API 问题响应在写入时按当前请求语言翻译。语言切换使用 `?lang=` 参数并由中间件写入 Cookie。

## JML 入站

HR 或 IdP 通过 `POST /jml/events` 推送结构化的入职（joiner）、转岗（mover）与离职（leaver）事件。该路由只使用 HMAC-SHA256 认证，不要求管理令牌。请求使用 `ATRIUM_JML_SECRET` 计算 HMAC-SHA256：请求头 `X-Atrium-JML-Timestamp` 为 Unix 秒或 RFC3339 时间，`X-Atrium-JML-Signature` 为 `hex(HMAC-SHA256(secret, timestamp + "\n" + body))`；时间戳超出 “应用配置”中的 JML 重放窗口（默认 5 分钟）的请求被拒绝。事件正文为：

```json
{
  "event_id": "hr-2026-000123",
  "event_type": "joiner",
  "occurred_at": "2026-12-13T08:00:00Z",
  "tenant": "acme",
  "user": {
    "id": "可选，mover/leaver 可按 id、username 或 email 定位",
    "username": "alice",
    "email": "alice@acme.test",
    "display_name": "Alice",
    "locale": "zh-CN"
  },
  "org_units": ["engineering"],
  "groups": ["staff"],
  "primary_org_unit": "engineering",
  "reason": "离职原因"
}
```

`event_id`、`event_type`、`occurred_at` 与 `tenant` 必填；joiner 还必须提供 `user.username` 与 `user.email`。joiner 创建 `active` 账号并写入随机初始口令（需通过自助服务重置），mover 以请求中的组织单元与用户组替换现有成员关系，leaver 在同一条事务中禁用账号、撤销会话与刷新令牌。`jml_event` 以 `event_id` 为主键记录处理结果，重试返回 `duplicate` 而不会重复副作用；接受、重复与拒绝事件都写入审计链。
