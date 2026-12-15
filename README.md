# Atrium

统一身份与通信融合平台。中心账号服务器是唯一权威身份源，负责凭证、多因素认证、授权、审计与目录变更；Matrix 承担会话与消息传输，由独立同步服务按变更流执行身份、房间权限与加密策略。

## 组成

| 组件 | 路径 | 职责 |
|---|---|---|
| `identityd` | `cmd/identityd` | OIDC 提供者、登录与多因素认证、自助服务、管理接口、审计链、变更流 |
| `syncsd` | `cmd/syncsd` | 消费变更流，在 Matrix 侧创建身份、停用账号、写入房间权限与加密状态，邀请归档参与者，暴露应用服务回调与指标 |
| `archiver` | `archiver/` | 组织可审计路径的无头客户端：加入加密房间、解密、归档、受审计的检索接口 |
| `client` | `client/` | 品牌化 Web 客户端：组织账号登录、空间与会话、设备验证、密钥备份恢复、加密附件与新建私密会话，默认运行于 `/app/`，相对构建产物也可挂到其他前缀 |
| `internal/identity/policy` | `internal/identity/policy` | 纯决策函数：权限并集与分级授权、多因素触发、加密策略 |
| `schema` | `schema` | 最新数据库结构：PostgreSQL 与 libSQL 两份完整结构、幂等种子数据与空库/已有库对账来源 |

## 配置分层

环境变量只承担进程引导与部署集成：数据库连接、监听地址、签发者、TLS 与 SAML 签名材料、签名密钥、字段加密密钥、管理令牌与指标令牌摘要、秘密提供者、日志、首次安装以及 Matrix 控制面。这些值在数据库打开之前就必须可用，或用于保护数据库与设置本身。

普通运行时配置由代码默认值与数据库 `app_setting` 目录共同决定，并在管理控制台“应用配置”中维护：SMTP、Matrix 集成与同步调优、第三方登录、上游 OIDC、口令策略、会话与令牌生命周期、速率限制、WebAuthn、注册租户、默认语言、平台身份邮箱关联、审计与登录防护、可信代理与 CORS、归档保留、JML 重放窗口与安全告警。

优先级固定为：代码默认值 < 数据库设置。首次启动（以及目录新增配置项后的首次启动）会从现有环境变量补种非空值，以兼容已有部署；此后环境变量不再覆盖数据库，保存设置也不会修改进程环境。`atrium.env` 仍由部署工具生成，并为 Matrix/MAS 脚本保留邮件与 Matrix 值的镜像，但账号服务器与同步服务只读取数据库快照。

## 技术选型

Go 1.27，单一语言贯穿两个服务：OIDC 与 WebAuthn 的成熟库、单静态二进制带来的部署与扩容成本优势，以及与 Matrix 应用服务协议的直接 HTTP 对接。Web 客户端使用 TypeScript、官方 `matrix-js-sdk` 与 Rust 加密实现，由 Vite 构建为静态资源。

## 目录结构

```
atrium/
  build-windows.ps1    Windows 分发包构建
  cmd/identityd        账号服务器入口
  cmd/syncsd           Matrix 同步服务入口
  internal/domain/events        领域事件类型
  internal/federation/matrix    Matrix 应用服务客户端、权限映射
  internal/federation/sync      变更流消费与幂等执行
  internal/identity/auth        口令、TOTP、恢复码、WebAuthn
  internal/identity/bootstrap   首次租户与管理员初始化
  internal/identity/console     管理后台模板、样式与渲染器
  internal/identity/detect      安全事件检测与告警投递
  internal/identity/httpapi     OIDC、登录、自助服务与管理接口
  internal/identity/oidc        签名密钥环、令牌签发与校验
  internal/identity/policy      授权、多因素与加密策略决策
  internal/identity/store       统一数据访问（PostgreSQL 与 libSQL/Turso）
  internal/identity/upstream     GitHub、QQ、微信与通用 OIDC 登录
  internal/platform             日志、HTTP 中间件、问题响应
  internal/platform/mail        交易邮件与告警邮件投递
  internal/platform/audit       审计哈希链
  internal/platform/config      环境配置加载与校验
  internal/platform/database    统一数据库适配、连接管理与结构对账执行
  internal/platform/crypto      字段级封装加密
  internal/platform/envfile     环境文件读取与合并
  internal/platform/i18n        语言协商、消息目录与本地化中间件
  internal/platform/id          UUIDv7 标识生成
  internal/setup                安装配置、数据库创建与原生服务驱动
  internal/setup/templates      安装界面 HTML
  internal/setup/assets         安装界面 CSS 与 JavaScript
  archiver             Rust 归档参与者
  client               品牌化 Web 客户端（TypeScript、matrix-js-sdk、Rust 加密）
  deploy               部署清单、应用服务注册、告警规则
  deploy/matrix/mas-templates  MAS 完整模板与翻译（上游 1.31.0）
  deploy/matrix/mas-theme      MAS 模板主题与账号页受控脚本
  docs                 架构与运维文档
  schema               最新数据库结构（PostgreSQL 与 libSQL，空库初始化与已有库自动对账）
```

## 快速开始

```bash
cd deploy
./up.sh
cat bootstrap.json
```

容器首次安装：

```bash
cd deploy
./first-run.sh
```

首次安装写入命名卷 `atrium-data`；远程安装端口必须配置 TLS 证书或显式确认由 TLS 反向代理终止，否则 `identityd` 会拒绝启动远程安装界面。完成后浏览器使用 `https://<域名>/console/`。需要显式配置或已有环境文件时，继续使用 `./up.sh` 与 `./gui.sh`。

Linux 原生服务部署：执行 `make build-linux`，把 `dist/atrium-linux-amd64` 复制到服务器，以 root 运行 `install-service.sh`，浏览器打开 `http://127.0.0.1:8090` 完成首次安装。详见 `deploy/linux.md`。

Windows 服务器：在仓库根目录执行 `.\build-windows.ps1`，把 `dist/atrium-windows-amd64` 复制到服务器，以管理员身份运行 `install-service.ps1`，浏览器完成首次安装。`-Zip` 同时生成压缩包。详见 `deploy/windows.md`。

一条命令完成密钥生成、数据库启动、数据库结构初始化和自动对账、租户与管理员创建、账号服务器启动。已有数据库启动时会按实际结构自动补齐缺失的表、可空或默认列、索引、触发器与函数；破坏性差异会快速失败并给出人工操作清单，可用 `identityd schema plan` 查看差异。默认使用 PostgreSQL；也可在 `deploy/atrium.env` 中把 `ATRIUM_DATABASE_URL` 与归档对应连接改为远程 `libsql://` 或本地 `file:` 路径，详见 `deploy/README.md` 与 [`docs/database.md`](docs/database.md)。启用 Matrix 使用 `./up.sh matrix`，启用归档使用 `./up.sh archive`，具体字段见 `deploy/README.md`。Matrix 层同时提供品牌化 Web 客户端，入口为 `https://<matrix 域名>/app/`；MAS 的登录、注册、恢复、同意、设备码与错误页由仓库内完整模板与翻译直接渲染为 Atrium 品牌界面；账号 React 页面保留上游应用；所有 MAS 页面加载同一同源受控脚本，把动态可见文案与整段原始 Matrix ID 行归一化为组织账号，协议属性不变。客户端安全面板支持 SAS 设备验证与恢复密钥/密钥备份，时间线支持加密图片、文件、音频与视频附件（上限 200 MiB），并可新建私密加密会话；详见 `client/README.md` 与 `deploy/matrix/README.md`。

在管理控制台“应用配置”中填写默认注册租户后，登录页提供自助注册与找回密码入口。GitHub、QQ、微信与通用 OIDC 登录同样在该页面维护，回调地址由站点域名自动生成，保存后写入数据库并重启服务生效。管理后台“品牌”页可以为每个租户设置独立的登录品牌。部署完成后，浏览器打开 `https://<域名>/console/`；站点域名为 `localhost` 时使用 `https://localhost:8443/console/`。使用 `bootstrap.json` 中的租户标识与管理员账号登录管理控制台。用户、组织单元、组、角色、加密与多因素策略、OIDC 客户端、空间与审计日志都可以在控制台完成。

本地从源码运行时，将 `ATRIUM_INSECURE_HTTP=true`、`ATRIUM_ISSUER=http://localhost:8443`，并按 `.env.example` 提供数据库连接、字段密钥与管理令牌摘要等引导值；普通运行时配置使用代码默认值，随后可在控制台调整。生产环境强制 TLS。数据目录默认是当前目录下的 `data`，可用 `--data-dir` 或 `ATRIUM_DATA_DIR` 指定：

```bash
go run ./cmd/identityd --data-dir ./data
```

首次安装会生成 `data/atrium.env`、`bootstrap.json`、密钥、证书与日志。界面提供简体中文与英文，通过浏览器语言、`atrium_locale` Cookie 与“应用配置”中的默认语言决定，页面右上角可以切换。

### Web 客户端

`client/` 由 Vite 构建为相对静态资源，不把 `/app/` 写死。默认由 Matrix 层发布在 `https://<matrix 域名>/app/`（Caddy `handle_path /app/*` 剥掉前缀）；同一份 `dist` 也可挂到 `/`、`/client/` 等其他前缀，只要前置代理剥掉该前缀。运行时配置由 `setup.sh` 生成并只读挂载，不写入镜像。本地开发：

```bash
cd client
npm ci
ATRIUM_DEV_MATRIX_URL=https://matrix.example.com npm run dev
```

开发服务器（默认 `http://localhost:5173/`）通过 Vite 代理访问 Matrix/MAS；登录会回到开发服务器来源，测试实例需允许该回调来源。详细部署与配置见 `deploy/matrix/README.md`，客户端说明见 `client/README.md`。

## 创建租户与客户端

```bash
curl -sS -X POST https://id.example.com/admin/v1/tenants \
  -H "Authorization: Bearer $ATRIUM_ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"slug":"acme","name":"Acme","admin_username":"admin","admin_email":"admin@acme.example","admin_password":"<合规口令>"}'

curl -sS -X POST https://id.example.com/admin/v1/clients \
  -H "Authorization: Bearer $ATRIUM_ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"tenant_id":"<tenant-id>","client_id":"matrix","name":"Matrix","redirect_uris":["https://matrix.example.com/oidc/callback"],"grant_types":["authorization_code","refresh_token"],"scopes":["openid","profile","email","offline_access"],"backchannel_logout_uri":"https://matrix.example.com/oidc/backchannel-logout"}'
```

客户端密钥只在创建响应中出现一次。公共客户端（例如移动应用）可以注册自定义 scheme 回调（如 `myapp://callback`），必须精确匹配、使用小写 scheme，且不能包含通配符或片段；机密客户端只能使用 `https` 或回环 `http` 回调。

## 关键不变量

- 审计日志只追加：数据库触发器拒绝 `UPDATE` 与 `DELETE`，每条记录以长度前缀编码链接到前一条的哈希。
- 状态集中于中心数据库（PostgreSQL 或 libSQL/Turso）：会话、令牌、检测状态与游标都在其中，没有额外缓存层；两种后端共用同一套数据访问代码与配置，细节见 [`docs/database.md`](docs/database.md)。
- 令牌与会话即时生效：会话撤销后，内省端点立即返回 `active: false`；刷新令牌轮换检测重用并撤销整个令牌族。
- 加密策略只在创建房间时生效：策略变更不重写存量房间的 `m.room.encryption`，变更事件是解释明文与密文的权威依据。
- 同步幂等：事件标识与处理器的组合唯一，重复消费不产生重复副作用。

## 平台身份层

- `platform_identity` 是跨租户的全局人员目录与成员关系图：`platform_identity_member` 把一个 `(tenant_id, user_id)` 租户账号关联到目录行。每个关联租户账号都通过该身份的凭据主账号（`platform_identity.credential_user_id`）认证：口令、MFA 因子、恢复码与锁定状态由主账号统一持有；角色、账号状态、会话与审计仍按租户账号隔离；目录 `suspended` 会在同一事务内撤销关联账号的登录会话与刷新令牌并阻止新令牌签发（激活不恢复会话，用户需重新登录），解除关联或合并不会停用租户账号或修改凭证。
- 当前数据库结构建立跨租户人员目录，目录邮箱索引为普通查找索引，并在 `app_user` 中包含 `email_verified_at`。“应用配置”中的平台身份邮箱关联策略 控制新建账号的邮箱关联：`all` 始终按邮箱关联，`verified`（默认）仅在邮箱已验证时关联、否则建立独立占位身份，`manual` 不自动关联；验证邮箱会安全合并私有占位身份。所有建号路径仍保证有可用目录身份，支持显式 merge/墓碑、平台审计与领域事件。
- 访问令牌、ID 令牌与 `/userinfo` 携带跨租户稳定的 `platform_id`（`sub` 仍是租户账号）；发现文档的 `claims_supported` 包含 `platform_id`。没有有效目录关联或目录不可用时签发、自省、`/userinfo` 与会话接口显式失败，不猜测声明；自省与会话校验按 `tenant_id` + `sub` 解析当前状态，旧令牌的 `platform_id` 声明不被信任。
- 管理 API `/platform/v1` 提供身份列表/详情、成员关系、关联/解除、状态切换与合并，要求平台服务凭据或 `platform.identity.read` / `platform.identity.manage`；租户管理员的权限目录不包含这两个键。持有 `platform.identity.read` 的运营账号还可在管理控制台“平台身份”页（`/console/platform/identities`）完成同一组操作：目录支持按筛选条件前后翻页、批量激活/暂停（单次最多 100 个）与带公式转义的 UTF-8 CSV 导出（上限 10000 行，超限拒绝而不是截断），详情页可在最终合并前预览成员关系转移与冲突数量；写操作要求 `platform.identity.manage` 与控制台 CSRF 校验。
- 契约：[`docs/platform-identity.md`](docs/platform-identity.md)；OpenAPI：[`docs/openapi/platform-identity.yaml`](docs/openapi/platform-identity.yaml)；TypeScript SDK：[`sdk/typescript`](sdk/typescript/README.md)。
- 限制：同一平台身份的关联账号共用一个凭据主账号，凭证不会按租户复制，解除关联后账号恢复使用自己的凭据状态；目录暂停会撤销会话与刷新令牌，但重新激活不会恢复它们；`platform_id` 仅对新签发或刷新后的令牌生效，旧令牌可继续缺少该声明直至过期（其有效性仍按 `sub` 解析当前目录状态）；邮箱自动关联受策略控制，不等同于把多个租户账号合并成同一登录主体。

## SCIM 2.0 预配

- 每个租户拥有独立的 SCIM 2.0 基础地址 `/scim/v2/tenants/<slug>`，使用租户 SCIM Bearer 令牌认证，不接受浏览器会话或 Cookie。
- 管理 API `/admin/v1/tenants/{tenantID}/scim-tokens` 创建、列出与撤销令牌；明文令牌只在创建响应中出现一次，数据库仅保存 SHA-256 摘要，创建与撤销写入审计。
- 支持 User 与 Group 的发现、查询、创建、替换、PATCH 与删除；过滤支持 `userName`、`emails.value`、`active` 与 `displayName eq`，分页上限 100。
- `active=false` 与用户删除会复用既有生命周期函数撤销会话与刷新令牌；删除为归档软删除，不返回口令、MFA 或会话信息。
- 当前数据库结构包含 `scim_token` 表；该表不改变平台身份或邮箱归并策略。
- 完整地址、映射、示例与限制见 [`docs/scim.md`](docs/scim.md)。

## 文档

- `docs/architecture.md`：部署拓扑、认证时序、同步链路、数据模型
- `docs/operations.md`：密钥轮换、时钟、降级策略、数据保留
- `docs/database.md`：统一数据库层、连接配置、当前结构与初始化
- `docs/scim.md`：SCIM 2.0 租户预配、令牌管理与字段映射
- `docs/saml-integration.md`：SAML 2.0 IdP 元数据、SP 登记、NameID/属性与安全边界
