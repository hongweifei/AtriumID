# Matrix 融合层交付

本目录提供 MAS、Synapse 与反向代理的参考编排。账号服务器与 `syncsd` 由主 compose 提供，Matrix 层加入同一个 `atrium_default` 网络。

## 前置条件

- 主部署已启动，`syncsd` 正在运行并监听 `127.0.0.1:8081`。
- `atrium.env` 已配置 `ATRIUM_MATRIX_AS_TOKEN`、`ATRIUM_MATRIX_HS_TOKEN`、`ATRIUM_MATRIX_REDIRECT_URI`、`ATRIUM_MATRIX_BACKCHANNEL_URI`。
- 回调地址使用 MAS 形式：
  - `https://<matrix 域名>/upstream/callback/<26 位 ULID>`
  - `https://<matrix 域名>/upstream/backchannel-logout/<同一 ULID>`
- 账号服务器上 `matrix` OIDC 客户端的回调与后通道地址已更新为该值（可在控制台“客户端”或“安装配置”修改）。
- TLS 证书包含站点域名与 `<matrix 域名>`；`init.sh` 与首次安装生成的自签名证书已包含两者。
- 以 root 运行 `setup.sh`：MAS 数据目录需要归属 UID 65532，模板/翻译目录只读挂载。Docker 与 Compose 可用，443 端口空闲。
- OIDC 客户端密钥通过 `ATRIUM_MAS_CLIENT_SECRET_FILE`（0600 文件）或 `ATRIUM_MAS_CLIENT_SECRET` 注入；缺省时从 `deploy/bootstrap.json` 读取。

## 启动

```bash
cd deploy/matrix
sudo ./setup.sh
```

脚本会：

1. 校验回调 ULID、`atrium.env` 与 OIDC 客户端密钥来源。
2. 生成 Matrix 数据库口令与 MAS/Synapse 共享密钥，把 OIDC 客户端密钥写入 `data/mas/secrets/oidc-client-secret`（0600），配置只引用 `client_secret_file`，不把密钥渲染进 YAML。
3. 用官方镜像生成 MAS 默认配置，再写入 OIDC 上游、品牌信息、完整模板/翻译路径、Synapse 管理 API、PostgreSQL 与公开地址；随后运行 `mas-cli templates check` 校验模板树。
4. 执行 MAS 数据库迁移。
5. 用官方镜像生成 Synapse 配置，写入 `matrix_authentication_service.secret_path` 与 appservice 注册。
6. 渲染 appservice 注册文件、品牌落地页、客户端运行配置 `data/client/config.js`、MAS 主题 `data/atrium/mas-brand.css` / `mas-brand.js`、Caddy 路由与 TLS。
7. 校验 `config.yaml`、`atrium.yaml`、`homeserver.yaml`、`appservice.yaml` 与密钥文件权限均为 0600（密钥目录 0700），不满足则终止。
8. 构建并启动 `matrix-postgres`、`mas`、`synapse`、`client`、`matrix-proxy`；MAS 以 UID 65532 运行，模板/翻译目录只读挂载。

访问：

- 品牌落地页：`https://<matrix 域名>/`
- Web 客户端：`https://<matrix 域名>/app/`
- 账号自助服务：`https://<站点域名>/self-service/`
- MAS 模板页面：`https://<matrix 域名>/login`、`/account`、`/consent/*`、`/device/*`、`/link`、`/register`、`/recover`、`/error`
- Synapse：`https://<matrix 域名>/_matrix/client/versions`
- OIDC 上游：`https://<站点域名>/.well-known/openid-configuration`

## 品牌与用户感知

`setup.sh` 读取以下变量（均可留空）：

| 变量 | 作用 |
|---|---|
| `ATRIUM_BRAND_NAME` | 服务名称，写入 MAS `branding.service_name` 与落地页标题；默认 `Atrium` |
| `ATRIUM_BRAND_LOGO_URI` | 落地页、Web 客户端与 MAS 模板主题使用的 logo 地址；留空时主题生成品牌首字母图标。MAS `1.31.0` 的 `branding` 不接受 `logo_uri`，模板通过 `/_atrium/mas-brand.css` 使用该值 |
| `ATRIUM_BRAND_POLICY_URI` / `ATRIUM_BRAND_TOS_URI` | 隐私政策与服务条款，写入 MAS 页脚与 OIDC 元数据 |
| `ATRIUM_BRAND_IMPRINT` | MAS 页脚法律声明 |
| `ATRIUM_BRAND_PRIMARY_COLOR` | 落地页、Web 客户端与 MAS 模板主题主色，`#RRGGBB`，默认 `#2563eb` |
| `ATRIUM_CLIENT_HOMESERVER_URL` | 可选；Web 客户端访问的 homeserver 地址。留空时使用页面同源地址，适合经 Caddy 反向代理的默认部署 |

`setup.sh` 用 `ATRIUM_BRAND_*` 生成 `data/atrium/mas-brand.css` 并复制受控账号脚本；两者由 Caddy 以 `/_atrium/*` 静态提供。`/` 是 Atrium 的静态品牌落地页，“账号管理”指向账号服务器的 `/self-service/`；`/app/` 是品牌化 Web 客户端。

### MAS 模板定制

固定的 MAS 镜像为 `1.31.0`（`sha256:6010a050…`），完整 `templates/` 与 `translations/` 已纳入 `deploy/matrix/mas-templates/`。来源、revision、许可与升级步骤见 `deploy/matrix/mas-templates/SOURCE.md`；这些上游文件的实际许可为 **AGPL-3.0-only OR LicenseRef-Element-Commercial**（不是 Apache-2.0），完整 AGPL 文本在同目录 `LICENSE`。

`setup.sh` 每次运行都会把完整模板树复制到 `data/mas/templates`、`data/mas/translations`，目录 0755、文件 0644，并随 `data/mas` 归属 UID 65532；Compose 以 `65532:65532` 运行 MAS，并把两个目录再次只读挂载。配置文件保持 0600、归属 65532。启动前执行 `mas-cli templates check`，缺失模板、Jinja 错误或翻译键错误会直接终止部署。

模板本身完成品牌化：

- `base.html` 提供 Atrium 页头、内容卡片、页脚与字体/布局；`components/footer.html` 保留 policy/TOS/imprint 合同。
- `pages/login.html` 去掉上游用户图标并改为组织账号登录说明；字段、CSRF、POST、错误与上游提供者链接不变。
- 注册（React）、恢复、同意、设备码、link、错误、登出页均使用同一品牌壳；表单 action、路由、错误码和 i18n 不变。
- `translations/*.json` 中可见的 `Matrix`/`homeserver` 文案改为组织账号/组织服务表述；同意与设备同意页不再显示 Matrix 服务域名。
- `mas-theme/render.py` 根据 `ATRIUM_BRAND_PRIMARY_COLOR`、`ATRIUM_BRAND_LOGO_URI` 生成主色、logo 与字体主题；CSS 覆盖 Compound 变量和布局，不内联脚本。
- 除模板引用的同源 `/_atrium/mas-brand.css` 与 `/_atrium/mas-brand.js` 外，不改写或替代其他脚本与样式；MAS 的 `/assets/*`、协议 URL、表单 `action` 与 CSRF/隐藏字段保持原样。

### 账号 React 页面

`/account/*` 是 MAS 预编译的 React 账号应用。账号服务器的 `/self-service/` 只有口令、MFA、语言与登录历史，不提供 Matrix 会话/设备管理，因此不把 `/account*` 路由到账号服务器。React 源码不在本仓库，无法在不重建上游前端的情况下改成模板；保留页面并采用唯一例外：

- `templates/base.html` 与 `templates/app.html` 各加载一次 `/_atrium/mas-brand.js`；继承 base 的页面与账号页都恰好只有一个脚本标签，不重复。
- 受控脚本不是 HTML 重写代理，而是同一份文档级品牌脚本：按固定映射改写可见文本与 `placeholder`/`title`/`aria-label`/`alt`，并把**整段文本节点**刚好是原始 Matrix ID（`^@[^\s:]+:[^\s]+$`，例如 `@alice:matrix.example.com`）的行替换为“组织账号”。这是可见 ID 归一化，不是协议重写。
- 使用 `MutationObserver` 处理 React 重渲染与后续 ID 行，只在新值不同时写 `nodeValue`/属性，不移动节点、不写 `element.value`、不碰 React 状态、表单值、`href`/`src`/`action` 或 `/_matrix/*`。显示名（如 `Alice`）保持不变。
- 该脚本是所有页面**唯一**的 DOM 文案例外；不存在服务端 HTML 文本替换代理。

Caddy 路由：

- 全部 MAS 模板页面（`/login`、`/account*`、`/consent*`、`/device*`、`/link*`、`/register*`、`/recover*`、`/reauth*`、`/error*`、`/sso*`、`/upstream*`）直连 `mas:8080`。
- `/_atrium/*` 由 Caddy 从 `data/atrium` 静态提供，`Cache-Control: no-store`。
- `/assets/*` 与 `/_matrix/client/.../(login|logout|refresh)` 也直连 `mas:8080`；其余 `/_matrix/*` 到 Synapse。

验证范围：

- `mas-cli templates check` 对完整模板/翻译树通过（固定镜像 1.31.0）。
- 真实浏览器验收：Playwright 1.66 Chromium headless 与 Firefox 161/geckodriver 分别访问同一套固定 MAS 1.31.0 + PostgreSQL + Caddy。注册、登录、登录后 `/account/`、同意、设备码 link、设备同意、恢复、404 错误页均渲染成功且标题含 Atrium；可见文本无 `Matrix`、`Matrix ID`、`homeserver`、原始 `@user:server` 或 `matrix.<domain>`，品牌名/logo/主色变量正确；登录表单提交后获得 `session` Cookie，设备码表单提交后 303 到 `/device/<id>`。账号 React 页等待 React 根内容、尝试 network idle 并断言动态文案与受控脚本生效。唯一浏览器控制台 404 是验收主动访问的不存在页面。MAS 无 CSP，未出现 CSP 拒绝。
- MAS 仍不发送 `Content-Security-Policy`；`X-Frame-Options: DENY` 保留，因此不需要调整 CSP。
- 浏览器验收为覆盖注册 React 模板，仅在临时测试配置启用 `account.password_registration_enabled`；生产 `setup.sh` 保持 `passwords.enabled: false`，`/register` 不提供本地注册，账号由账号服务器创建。恢复页在测试环境因未配置邮件传输显示 “Account recovery is disabled”，但品牌模板与页头页脚已覆盖。
- 账户拦截页（locked/deactivated/logged out）、恢复流程其余步骤与邮件模板由同一套模板继承，`templates check` 已全部渲染；真实浏览器仅覆盖上述主路径。
- 截图由验收脚本生成本地保留，未纳入仓库，避免二进制膨胀。

仍然保留的协议语义：

- `/_matrix/client/*` 与 `/_matrix/*` 客户端 API、OIDC discovery/JWKS 中的 `matrix_authentication_service` 声明、`urn:matrix:*` 授权类型与所有 Matrix 客户端/机器人。
- Matrix 用户标识 `@localpart:server`、房间别名、端到端加密与设备验证流程；这些是协议契约，不能用文案层隐藏。
- Synapse 联邦与 `/_synapse/*` 管理端点。
- 账号 React 页面内已编译的英文文案与原始 ID 行由 DOM 脚本改写，但 React 内部状态、预编译 JS 源码、`href`/`src`/`action`、输入值与协议标识保持原样；上游前端升级后需重新核对脚本映射版本。

## Web 客户端

`/app/` 由仓库根目录的 `client/` 构建，使用官方 `matrix-js-sdk` 与 Rust 加密实现（WASM 随镜像发布），不是模拟或占位界面。

- 登录：客户端读取 `/_matrix/client/v3/login` 的登录方式，发起 `m.login.sso` 并回到客户端入口（生产为 `/app/?loginToken=…`，其他部署前缀同理），随后以 `m.login.token` 换取会话；支持刷新令牌、刷新页面恢复会话以及调用 MAS 兼容登出端点。
- 会话：按邀请、空间与普通会话分组并支持搜索，显示未读与邀请标记；时间线展示发送者、时间与消息，可加载更早消息，支持 Enter 发送、Shift+Enter 换行。
- 安全：账号菜单“安全”展示设备验证状态、发起/接受 SAS emoji 与数字验证；可输入恢复密钥调用官方 key backup 恢复 API，缺少备份时可创建恢复密钥并启用备份，密钥只展示一次并支持复制/下载。加密房间会提示未验证设备与未备份状态，不会把密文当明文，也不会向未验证设备自动发送密钥。
- 附件与邀请：支持加密/未加密的图片、文件、音频与视频附件（认证媒体下载、官方附件加解密、上传失败就地提示）；视频使用浏览器原生播放器，无法解码时明确提示不支持；邀请可接受或拒绝；“新建会话”支持名称、组织账号邀请与私密加密房间。附件上限与三层请求体限制见下节。
- 加密：初始化 matrix-js-sdk Rust crypto 与 IndexedDB 持久化，加密房间显示明确标识；解密失败显示提示，加密未就绪时阻止发送，不会降级为明文。
- 运行时配置：nginx 在 `http://client:8080` 提供静态资源，Caddy 以 `handle_path /app/*` 剥掉前缀后转发；`setup.sh` 将 `ATRIUM_BRAND_*` 渲染为 `data/client/config.js` 并只读挂载到 `/usr/share/nginx/html/config.js`。该文件位于构建根，与部署前缀无关；镜像不内置 `config.js`，缺少挂载时客户端显示配置错误。客户端读取 `window.ATRIUM_CLIENT_CONFIG`，支持 `brandName`、`logoUri`、`primaryColor`、`privacyUri`、`termsUri` 与可选 `homeserverUrl`。配置中不含任何令牌或客户端密钥。
- 可访问性：键盘焦点样式、语义化地标与标签、状态播报；提供简体中文与英文，按浏览器语言初始化并记住手动切换。CSP 禁止内联脚本（只允许加载同源相对路径的 `config.js`），WASM 使用 `'wasm-unsafe-eval'` 而非 JavaScript `eval`。

### 构建、部署与本地开发

客户端使用相对 base 构建：`dist` 中的资源、`config.js` 与 `media-worker.js` 都不绑定 `/app/`。默认生产编排仍把同一份产物发布在 `https://<matrix 域名>/app/`：Caddy 的 `handle_path /app/*` 先剥掉 `/app/`，nginx 再从站点根提供文件，因此 `index.html`、`assets/*`、`config.js` 与 `media-worker.js` 都按相对路径解析。改挂到 `/`、`/client/` 等其他前缀时，只需让前置代理剥掉该前缀并转发到 `client:8080`，不需要为前缀重新构建，也不需要 nginx 的 `/app` 重写。`media-worker.js` 的响应头为 `Service-Worker-Allowed: /`，可在任意目录前缀下按页面实际路径注册；其余静态资源缓存、JavaScript MIME、`no-cache` 与 SPA 回退保持不变。

运行时配置不进入镜像：`client/Dockerfile` 在构建后删除 `dist/config.js`，Compose 始终把 `data/client/config.js` 只读挂载到 `/usr/share/nginx/html/config.js`。该文件与 `media-worker.js` 都位于构建根，与部署前缀无关。未挂载配置时客户端显示可操作的配置错误，而不是使用镜像内默认值。

本地开发：

```bash
cd client
npm ci
ATRIUM_DEV_MATRIX_URL=https://matrix.example.com npm run dev
```

Vite 开发服务器（默认 `http://localhost:5173/`）运行同源 SPA，并把 Matrix/MAS 请求代理到 `ATRIUM_DEV_MATRIX_URL`，避免为开发来源开放 CORS。开发配置来自 `client/public/config.js`；保持 `homeserverUrl` 为空即可使用同源代理。登录经 SSO 后回到开发服务器来源（默认 `http://localhost:5173/`）；若测试实例限制回调来源，需要显式允许该开发来源。生产回调仍是 `https://<matrix 域名>/upstream/callback/<ULID>`，不要把生产配置改成开发地址。目标站点使用自签名证书时，需让开发代理信任该证书（例如通过 `NODE_EXTRA_CA_CERTS`）。

以上只说明构建与开发服务器配置；仓库未提供真实浏览器或真实 MAS/Synapse 登录的端到端测试。

限制：

- 安全面板依赖 MAS/Synapse 提供交叉签名与 key backup；首次登录的未验证设备无法自行完成验证，需在已登录设备上进入“安全”接受/发起 SAS。真实跨设备验证与备份恢复未在离线环境执行。
- MAS 模板与 `mas-templates/` 按 1.31.0 固定；升级镜像时必须重新提取完整模板/翻译、重新应用 Atrium 修改、更新 `UPSTREAM-MANIFEST` 并运行 `mas-cli templates check`。账号 React 文案映射同样按 1.31.0 固定。
- 视频依赖浏览器解码能力；不支持的编码显示“不支持此视频格式”。媒体下载整体保存为 Blob，大视频会占用较多内存；媒体下载依赖 Synapse 认证媒体端点，旧版服务器或未启用认证媒体时会显示加载错误。

## 请求体上限与媒体上传

Matrix 媒体上传（`/_matrix/*`）经 Caddy 直接转发到 Synapse，不经过 `client` 容器的 nginx。相关限制共有三层：

| 层级 | 配置位置 | 值 | 实际作用范围 |
|---|---|---|---|
| Caddy（`matrix-proxy`） | `data/Caddyfile` 中站点块的 `request_body { max_size 201MiB }` | 201 MiB（210763776 字节） | 整个 `https://<matrix 域名>` 站点的请求体硬上限，`Content-Length` 超限时在转发前直接返回 413 |
| nginx（`client`，仅静态站点） | `client/nginx.conf` 的 `client_max_body_size 201m` | 201 MiB（210763776 字节） | 只约束发往 `client:8080` 的 `/app/*` 请求；媒体上传不经过该容器，因此该值不参与 Matrix 媒体上传判定 |
| Synapse | `data/synapse/homeserver.yaml` 的 `max_upload_size` | 209715200 字节（200 MiB） | 真正的 Matrix 媒体上传上限；超过时 Synapse 返回 `M_TOO_LARGE` |

实际决定 Matrix 媒体上传大小的是 **Synapse 的 `max_upload_size`**。Caddy 与 nginx 的 201 MiB 都略高于 200 MiB，只作为代理层保护，并留出请求头/协议开销余量，避免代理层先于 Synapse 拒绝客户端允许的 200 MiB 文件。

注意 Caddy `request_body` 的 `max_size` 由 go-humanize 解析，`MB` 是十进制（1 MB = 1000000 字节），`MiB` 才是二进制。写成 `201MB` 会得到 201000000 字节，反而低于 Synapse 的 209715200，导致客户端允许的 200 MiB 文件被 Caddy 以 413 拒绝；因此这里使用 `201MiB`。该指令要求 Caddy 2.10.0 或更高版本，并在 2.10 中标记为实验性；`compose.yaml` 使用 `caddy:2-alpine`，升级或更换镜像前应确认版本支持。

修改 `max_upload_size` 后，必须重新运行 `setup.sh` 重新生成 `homeserver.yaml`，并重建或重启 Synapse 容器后才会生效：

```bash
docker compose --env-file matrix.env -f compose.yaml up -d --force-recreate synapse
```

只重启 `matrix-proxy` 或只改客户端显示上限不会改变服务端上传限制。Caddy 配置变更则需要重建 `matrix-proxy` 容器；修改 `client/nginx.conf` 需要重新构建 `client` 镜像。

## 生产要求

- 证书必须由 MAS 信任的 CA 签发；自签名证书必须把 CA 证书挂载进 MAS，并设置 `SSL_CERT_FILE`。`ATRIUM_MAS_DISCOVERY_MODE=insecure` 仅用于隔离测试。
- 反向代理只暴露 443，未暴露联邦 8448；需要联邦时另行配置。
- MAS 已以 UID 65532 运行，`data/mas` 由 `setup.sh` 归属 65532，配置/密钥 0600；Synapse 参考编排仍以 root 运行以读取其 0600 配置，若改为非 root 必须同步调整 `data/synapse` 属主与权限。
- OIDC 客户端密钥优先使用 `ATRIUM_MAS_CLIENT_SECRET_FILE` 或 `deploy/bootstrap.json`；环境变量会被子进程继承，仅作兼容。
- MAS 数据目录、数据库备份、升级与回滚由部署方负责；本目录独立于账号服务器快照。
- MAS 上游账号导入、Matrix 客户端登录与后通道登出应在目标网络完成验收。

## 运维

```bash
docker compose --env-file matrix.env -f compose.yaml logs -f mas
docker compose --env-file matrix.env -f compose.yaml restart mas
```

MAS 配置同步在启动时执行；删除上游提供者需 `mas config sync --prune`。配置与密钥位于 `data/`，不得提交版本库。`data/mas/secrets/oidc-client-secret`、`data/mas/secrets/synapse-secret`、`data/mas/atrium.yaml` 与 `data/synapse/homeserver.yaml` 必须保持 0600。
