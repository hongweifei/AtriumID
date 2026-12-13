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
- Docker 与 Compose 可用，443 端口空闲。
- OIDC 客户端密钥通过 `ATRIUM_MAS_CLIENT_SECRET_FILE`（0600 文件）或 `ATRIUM_MAS_CLIENT_SECRET` 注入；缺省时从 `deploy/bootstrap.json` 读取。

## 启动

```bash
cd deploy/matrix
./setup.sh
```

脚本会：

1. 校验回调 ULID、`atrium.env` 与 OIDC 客户端密钥来源。
2. 生成 Matrix 数据库口令与 MAS/Synapse 共享密钥，把 OIDC 客户端密钥写入 `data/mas/secrets/oidc-client-secret`（0600），配置只引用 `client_secret_file`，不把密钥渲染进 YAML。
3. 用官方镜像生成 MAS 默认配置，再写入 OIDC 上游、品牌信息、Synapse 管理 API、PostgreSQL 与公开地址；监听沿用镜像默认的 web/internal 监听器。
4. 执行 MAS 数据库迁移。
5. 用官方镜像生成 Synapse 配置，写入 `matrix_authentication_service.secret_path` 与 appservice 注册。
6. 渲染 appservice 注册文件、品牌落地页、客户端运行配置 `data/client/config.js`、MAS 品牌配置 `data/mas-brand.json`、Caddy 路由与 TLS。
7. 校验 `config.yaml`、`atrium.yaml`、`homeserver.yaml`、`appservice.yaml` 与密钥文件权限均为 0600（密钥目录 0700），不满足则终止。
8. 构建并启动 `matrix-postgres`、`mas`、`mas-brand`、`synapse`、`client`、`matrix-proxy`。

访问：

- 品牌落地页：`https://<matrix 域名>/`
- Web 客户端：`https://<matrix 域名>/app/`
- 账号自助服务：`https://<站点域名>/self-service/`
- MAS 上游页面：`https://<matrix 域名>/login`、`/account`、`/consent/*`、`/device/*`、`/link`
- Synapse：`https://<matrix 域名>/_matrix/client/versions`
- OIDC 上游：`https://<站点域名>/.well-known/openid-configuration`

## 品牌与用户感知

`setup.sh` 读取以下变量（均可留空）：

| 变量 | 作用 |
|---|---|
| `ATRIUM_BRAND_NAME` | 服务名称，写入 MAS `branding.service_name` 与落地页标题；默认 `Atrium` |
| `ATRIUM_BRAND_LOGO_URI` | 落地页、Web 客户端与 MAS 品牌样式表使用的 logo 地址；留空则不显示。MAS `1.31.0` 的 `branding` 已不接受 `logo_uri`，因此不再写入 MAS 配置 |
| `ATRIUM_BRAND_POLICY_URI` / `ATRIUM_BRAND_TOS_URI` | 隐私政策与服务条款，写入 MAS 页脚与 OIDC 元数据 |
| `ATRIUM_BRAND_IMPRINT` | MAS 页脚法律声明 |
| `ATRIUM_BRAND_PRIMARY_COLOR` | 落地页、Web 客户端与 MAS 品牌样式表主色，`#RRGGBB`，默认 `#2563eb` |
| `ATRIUM_CLIENT_HOMESERVER_URL` | 可选；Web 客户端访问的 homeserver 地址。留空时使用页面同源地址，适合经 Caddy 反向代理的默认部署 |

`setup.sh` 把品牌项写入 `data/mas-brand.json`（不含密钥），只读挂载给 `mas-brand`。`/` 是 Atrium 生成的静态品牌落地页，“账号管理”指向账号服务器的 `/self-service/`；`/app/` 是品牌化 Web 客户端。

### MAS 原生页面的品牌层

固定的 MAS 镜像为 `1.31.0`（`sha256:6010a050…`）。它原生支持 `branding.service_name`、`policy_uri`、`tos_uri`、`imprint`，但不支持配色、logo，也不能隐藏模板中的协议词汇。该版本也支持 `templates.path` / `templates.translations_path` 整套模板覆盖，但模板加载器要求目录内包含全部模板文件，缺失任何一个都会拒绝启动；Atrium 没有复制整套上游模板，而是在 Caddy 与 MAS 之间增加窄口径 Go 代理 `deploy/matrix/mas-brand`。

代理行为：

- 只处理状态码 2xx 且 `Content-Type: text/html` 的响应；`/assets/*` 直连 MAS，JSON、重定向、`Set-Cookie`、`Location`、`Cache-Control` 与 WebSocket 不经过改写。
- 在 `<head>` 依次注入 `/_atrium/mas-brand.css` 与 `defer` 的 `/_atrium/mas-brand.js`；样式表与脚本都只使用同源资源，不内联代码。
- 服务端只改写可见文本节点，以及 `placeholder`、`title`、`aria-label`、`alt`；输入值、`meta` 内容、隐藏字段（含 CSRF）与表单状态不改写。
- 不改写 `<script>`、`<style>`、`<pre>`/`<code>`、`href`、`src`、`action`、隐藏字段、JSON、`@localpart:server` 或 URL。
- 响应已压缩、超过 2 MiB、不是完整文档或解析/序列化失败时，原样返回上游 HTML，不返回空白页。
- `/_atrium/mas-brand.js` 使用 `Cache-Control: no-store` 与 `X-Atrium-Mas-Brand`，在 DOM ready 后按同一映射改写可见文本和属性，并用 `MutationObserver` 处理 MAS React 账号页的后续渲染；只在新值与旧值不同时写入，避免变更循环。
- MAS 1.31.0 本身不发送 `Content-Security-Policy`。若上游额外添加了 CSP 且 `script-src`/`style-src` 未允许 `'self'`，代理只为这两类指令追加 `'self'`，保留其余指令，并记录日志；实际 MAS 响应无需调整。若 CSP 使用 `'strict-dynamic'`，追加 `'self'` 不足以授权品牌脚本，代理会明确记录警告，需要额外提供 nonce 或调整该指令。
- 映射版本为 `2026-12-13-mas-1.31.0`，同时写入响应头 `X-Atrium-Mas-Brand`：

| 原文 | 替换 |
|---|---|
| `Matrix Authentication Service` | `ATRIUM_BRAND_NAME` |
| `Matrix ID` | `组织账号` |
| `Matrix`（独立单词；`Matrix.org`、`matrix.example.com` 等域名不匹配） | `ATRIUM_BRAND_NAME` |
| `homeserver`、`Homeserver`、`Home server` | `服务地址` |

Caddy 路由：

- `/login`、`/logout`、`/refresh`、`/account`、`/account/*`、`/consent`、`/consent/*`、`/device`、`/device/*`、`/link`、`/link/*`、`/register`、`/register/*`、`/recover`、`/recover/*`、`/reauth`、`/reauth/*`、`/error`、`/error/*`、`/sso`、`/sso/*`、`/upstream`、`/upstream/*` → `mas-brand:8080`。
- `/_atrium/*`（品牌样式表与 DOM 脚本）→ `mas-brand:8080`。
- `/assets/*` 与 `/_matrix/client/.../(login|logout|refresh)` → 直连 `mas:8080`；其余 `/_matrix/*` → Synapse。
- `mas-brand:8080/health` 供 Compose 健康检查；`/_atrium/mas-brand.css` 缓存 5 分钟，`/_atrium/mas-brand.js` 不缓存。

验证范围：

- 从固定镜像渲染 `login`、`account/logged_out`、`consent`、`device_consent`、`device_link`、`registration_token`、`app` 页面并作为代理夹具测试。
- 在 Docker 中运行固定 MAS 1.31.0 与代理，使用真实登录会话请求 `/login`、`/recover`、`/link`、`/authorize` 重定向后的 `/consent/<id>`、设备码提交后的 `/device/<id>` 以及登录后的 `/account/`。这些页面均为 200，返回 HTML 已注入品牌样式与脚本，可见文本中没有 `Matrix`/`Matrix ID`/`homeserver`；登录表单与设备码表单的 POST、`Set-Cookie`、`303 Location` 均正常。
- MAS 1.31.0 的响应头中没有 `Content-Security-Policy`，因此没有为真实部署改写 CSP；`X-Frame-Options: DENY` 保留。代理对假设性 CSP 的 `'self'` 补充有单元与集成测试。
- `/account/` React 页面在 jsdom 中注入模拟 React 渲染内容并触发再次渲染，验证 `MutationObserver` 会改写新增文本/`placeholder`，同时保持 `@user:server`、`/_matrix/*`、`href`、`src`、`action`、CSRF/隐藏字段与 `<pre>` 不变。没有可用的无头浏览器，因此未在真实 React 运行时执行完整账号页交互。

仍然保留 Matrix 原生语义的界面：

- `/_matrix/client/*` 与 `/_matrix/*` 客户端 API、OIDC discovery/JWKS 中的 `matrix_authentication_service` 声明、`urn:matrix:*` 授权类型与所有 Matrix 客户端/机器人。
- Matrix 用户标识 `@localpart:server`、房间别名、端到端加密与设备验证流程；这些是协议契约，不能靠品牌层隐藏。
- Synapse 联邦与 `/_synapse/*` 管理端点（仅回环暴露的部分仍按原样）。
- `/account/*` 是 MAS 的 React 应用：HTML 由代理注入样式与 DOM 脚本，React 渲染出的可见文本/`placeholder` 等由 `MutationObserver` 改写；`/assets/*` 中已编译的 JS 源码、React 内部状态与协议标识不变。页面文本若由 React 再次写回原生词，观察器会再次改写；脚本只写 `nodeValue` 与白名单属性，不移动节点、不写 `element.value` property，避免破坏 React 状态。

## Web 客户端

`/app/` 由仓库根目录的 `client/` 构建，使用官方 `matrix-js-sdk` 与 Rust 加密实现（WASM 随镜像发布），不是模拟或占位界面。

- 登录：客户端读取 `/_matrix/client/v3/login` 的登录方式，发起 `m.login.sso` 并回到 `/app/?loginToken=…`，随后以 `m.login.token` 换取会话；支持刷新令牌、刷新页面恢复会话以及调用 MAS 兼容登出端点。
- 会话：按邀请、空间与普通会话分组并支持搜索，显示未读与邀请标记；时间线展示发送者、时间与消息，可加载更早消息，支持 Enter 发送、Shift+Enter 换行。
- 安全：账号菜单“安全”展示设备验证状态、发起/接受 SAS emoji 与数字验证；可输入恢复密钥调用官方 key backup 恢复 API，缺少备份时可创建恢复密钥并启用备份，密钥只展示一次并支持复制/下载。加密房间会提示未验证设备与未备份状态，不会把密文当明文，也不会向未验证设备自动发送密钥。
- 附件与邀请：支持加密/未加密的图片、文件、音频与视频附件（认证媒体下载、官方附件加解密、上传失败就地提示）；视频使用浏览器原生播放器，无法解码时明确提示不支持；邀请可接受或拒绝；“新建会话”支持名称、组织账号邀请与私密加密房间。附件上限与三层请求体限制见下节。
- 加密：初始化 matrix-js-sdk Rust crypto 与 IndexedDB 持久化，加密房间显示明确标识；解密失败显示提示，加密未就绪时阻止发送，不会降级为明文。
- 运行时配置：nginx 在 `http://client:8080` 提供静态资源，Caddy 以 `handle_path /app/*` 转发；`setup.sh` 将 `ATRIUM_BRAND_*` 渲染为 `data/client/config.js` 并只读挂载到 `/usr/share/nginx/html/config.js`。客户端读取 `window.ATRIUM_CLIENT_CONFIG`，支持 `brandName`、`logoUri`、`primaryColor`、`privacyUri`、`termsUri` 与可选 `homeserverUrl`；配置缺失或无效时显示可操作错误页。配置中不含任何令牌或客户端密钥。
- 可访问性：键盘焦点样式、语义化地标与标签、状态播报；提供简体中文与英文，按浏览器语言初始化并记住手动切换。CSP 禁止内联脚本（仅允许加载 `/app/config.js`），WASM 使用 `'wasm-unsafe-eval'` 而非 JavaScript `eval`。

限制：

- 安全面板依赖 MAS/Synapse 提供交叉签名与 key backup；首次登录的未验证设备无法自行完成验证，需在已登录设备上进入“安全”接受/发起 SAS。真实跨设备验证与备份恢复未在离线环境执行。
- MAS 服务端模板页面与 `/account/*` React 页面由 `mas-brand` 的服务端转换与同源 DOM 脚本改写可见术语；品牌映射与 HTML 结构按 MAS `1.31.0` 固定，升级镜像时必须重新核对映射版本与夹具。JS 源码、`@localpart:server`、`/_matrix/*`、表单 action 与 href/src 不在改写范围内。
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
- MAS 与 Synapse 容器应以固定非 root 用户运行，并收紧数据目录访问权限。当前参考编排仍以 root 运行以读取 0600 配置；改为非 root 时必须同步调整文件属主与权限。
- OIDC 客户端密钥优先使用 `ATRIUM_MAS_CLIENT_SECRET_FILE` 或 `deploy/bootstrap.json`；环境变量会被子进程继承，仅作兼容。
- MAS 数据目录、数据库备份、升级与回滚由部署方负责；本目录独立于账号服务器快照。
- MAS 上游账号导入、Matrix 客户端登录与后通道登出应在目标网络完成验收。

## 运维

```bash
docker compose --env-file matrix.env -f compose.yaml logs -f mas
docker compose --env-file matrix.env -f compose.yaml restart mas
```

MAS 配置同步在启动时执行；删除上游提供者需 `mas config sync --prune`。配置与密钥位于 `data/`，不得提交版本库。`data/mas/secrets/oidc-client-secret`、`data/mas/secrets/synapse-secret`、`data/mas/atrium.yaml` 与 `data/synapse/homeserver.yaml` 必须保持 0600。
