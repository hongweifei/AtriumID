# Atrium Web 客户端

`client/` 是 Atrium 的品牌化 Web 客户端，使用 TypeScript、Vite、官方 `matrix-js-sdk` 与官方 `@matrix-org/matrix-sdk-crypto-wasm`。构建产物是**路径无关**的静态站点：同一份 `dist` 可挂在 `/app/`、`/client/` 或站点根目录，无需重新构建或改写资源路径。

## 运行、构建与打包

```bash
cd client
npm ci
npm run typecheck
npm run test
npm run build
npm run preview   # 预览 dist，默认 http://127.0.0.1:4173/
```

- `vite.config.ts` 使用 `base: "./"`：`index.html` 只引用 `./config.js`、`./assets/*`，媒体 worker 与服务注册作用域都从文档基址推导。
- 所有部署基址解析集中在 `src/base.ts`：由 `document.baseURI` 得到基址 URL/路径，再据此解析运行时配置、`media` 代理路径与 worker 注册参数。入口 URL 必须以 `/` 结尾（`https://host/app` 在浏览器语义中按文件处理）；Caddy 与 nginx 均会把 `/app` 重定向到 `/app/`。
- 构建默认开启 chunk 拆分：`matrix-js-sdk` / `matrix-sdk-crypto-wasm` 及两个 Matrix 辅助包进入 `assets/matrix-vendor-*.js`，样式独立为 `assets/*.css`；WASM 仍由 Vite 以 `import.meta.url` 相对路径发出，位于同一 `assets/` 目录，因此任何前缀下都能加载。`chunkSizeWarningLimit` 设为 1400 kB，与实际的 Matrix vendor 体积匹配。
- 产物清单：`index.html`、`config.js`、`media-worker.js`、`assets/*.js`、`assets/*.css`、`assets/matrix_sdk_crypto_wasm_bg-*.wasm`。

## 开发服务器与代理

`npm run dev` 启动 Vite 开发服务器（`http://127.0.0.1:5173/`），并只把 Matrix/MAS 请求转发到配置的目标：

```bash
cp .env.example .env      # 可选；不建 .env 时使用默认值
# ATRIUM_DEV_MATRIX_URL=http://127.0.0.1:8008
npm run dev
```

- `ATRIUM_DEV_MATRIX_URL` 由 Vite 通过 `loadEnv` 读取（`.env`、`.env.local` 等），默认 `http://127.0.0.1:8008`；只接受 `http://` / `https://`，非法值会让启动直接失败。
- 代理路径：`/_matrix`（含 WebSocket）、`/.well-known/openid-configuration`、`/jwks.json`、`/userinfo`、`/token`、`/introspect`、`/revoke`、`/authorize`、`/login`、`/logout`、`/consent`、`/register`、`/recover`、`/forgot-password`、`/reset-password`、`/verify-email`、`/upstream`、`/self-service`、`/account`，全部 `changeOrigin`，本地自签名证书不做校验（`secure: false`）。
- 只指向裸 Synapse（`http://127.0.0.1:8008`）时，`/_matrix` 与 OIDC discovery 可用，但 MAS 的 `/login`、`/token`、`/authorize`、`/userinfo` 等会 404。要覆盖完整登录流程，把该变量设为生产同构的 Caddy 站点源（如 `https://matrix.example.com`）。
- MAS/Synapse 前置条件：目标源能返回 `/_matrix/client/v3/login` 的 `m.login.sso` 登录流，且 OIDC discovery（`/.well-known/openid-configuration`）指向的 `authorization_endpoint`、`token_endpoint` 与浏览器实际访问的源一致。
- 登录回调：客户端用**当前部署基址**作为 OIDC `redirect_uri`。开发时是 `http://127.0.0.1:5173/`，需在 MAS/OIDC 客户端允许列表中加入该地址（如使用 `--port` 改了端口，同步改允许列表），否则回调会被拒绝。
- `npm run preview` 使用同一套代理（`preview.proxy`），默认 `http://127.0.0.1:4173/`，用于验证 `dist` 的静态产物。
- `/app/` 只是当前生产部署的默认路由，不是客户端的构建假设；开发与预览都在站点根路径下提供页面。

运行时配置：开发时加载 `public/config.js`，生产由 `deploy/matrix/setup.sh` 根据 `ATRIUM_BRAND_*` 生成 `deploy/matrix/data/client/config.js` 并只读挂载到 nginx 的 `/usr/share/nginx/html/config.js`。`index.html` 以相对路径 `./config.js` 加载它；客户端读取 `window.ATRIUM_CLIENT_CONFIG`，支持 `brandName`、`logoUri`、`primaryColor`、`privacyUri`、`termsUri` 与可选的 `homeserverUrl`（默认同源）。配置缺失或非法时显示可操作错误页，不静默回退，刷新页面即重新读取配置。

## 部署前缀与缓存

- 静态站点可部署在任意前缀；只有两处需要服务端按前缀配合：
  - `/config.js`、`/index.html`、`/media-worker.js` 需要 `no-cache`（生产 nginx 已这样配置）；
  - `media-worker.js` 需要用 `Service-Worker-Allowed` 授予其所在前缀的作用域；生产 nginx 固定返回 `Service-Worker-Allowed: /`，因此 `/app/`、`/client/` 或根部署都能按主文档基址注册。缺少该响应头时，浏览器会拒绝非脚本目录的作用域，客户端自动回退到 Blob 播放。
- 资源与 `assets/*.wasm` 可长期缓存；构建文件名带内容哈希，跨前缀共用同一份缓存。

## 登录与加密

- 登录从 `/_matrix/client/v3/login` 登录流选择 `m.login.sso`，经 MAS 返回 `loginToken` 后以 `m.login.token` 换取会话；`redirect_uri` 取当前部署基址。会话保存在 localStorage，SDK 同步与 Rust crypto 状态保存在 IndexedDB，并在访问令牌到期前使用官方 `/refresh` 刷新。
- 登出先调用远端 `logout(true)`，无论成功失败都清理 SDK 的 sync/crypto 存储与本地会话 vault，最后停止客户端。
- Rust crypto 初始化后默认不信任未验证设备（`globalBlacklistUnverifiedDevices = true`）。加密房间不会降级为明文；加密未就绪时阻止发送。

## 安全面板

账号菜单中的“安全”提供：

- 当前设备与其他自有设备的验证状态；
- SAS 设备验证（emoji 与数字、确认、不匹配、取消、超时、错误），完成后刷新设备状态；
- 使用恢复密钥调用官方 `storeSessionBackupPrivateKey` 与 `restoreKeyBackup`，显示恢复进度、成功与错误；
- 未启用备份时创建恢复密钥并启用备份；恢复密钥只展示一次，支持复制与下载。

## 邀请、附件与新建会话

- 邀请可直接接受或拒绝；拒绝后邀请从列表移除。
- `m.image`、`m.audio`、`m.video` 与 `m.file` 通过认证媒体接口下载；加密附件（含视频）由官方 `EncryptedAttachment` / `Attachment` 解密后渲染，密文不会作为文本显示。图片内联、音频与视频提供浏览器播放控件，文件提供下载。
- 视频使用 `<video controls playsinline preload="metadata">` 播放；媒体获取失败显示“无法加载附件。”，解密失败显示“无法解密附件；可能缺少本设备密钥。”，只有浏览器编解码或容器错误显示“不支持此视频格式。”并清除播放器，不会留下损坏播放器。
- 发送附件使用文件选择器，图片、音频、视频与其他文件都会按 MIME 归类；加密房间先由官方 `Attachment.encrypt` 加密后上传，上传中/成功/失败都在输入区就地显示。发送成功后刷新房间列表与时间线。
- 附件上限为 **200 MiB**（209715200 字节），超限在读取文件内容或上传前拒绝。
- “新建会话”支持名称、组织账号邀请与私密房间（创建时启用端到端加密），成功后刷新并打开新会话。

## 媒体播放与 Range

- 未加密的 `m.video` / `m.audio` 使用 `<部署基址>media?url=<mxc>`（`/app/` 部署时即 `/app/media?url=…`，根部署时即 `/media?url=…`）由 Service Worker 代理。播放器直接向该地址请求，浏览器用 `Range` 请求按需读取，视频不会整段读入内存。
- Service Worker 脚本以相对文档基址的 `media-worker.js` 注册，`scope` 即部署基址；worker 从**自身脚本 URL** 推导媒体端点（同级 `media` 路径），不硬编码 `/app/media`。
- Service Worker 仅在收到页面 `postMessage` 的 Access Token 与 homeserver 后工作；Token 只保存在 worker 内存，刷新时更新、登出时清空，不写入 URL、DOM 或日志。未配置 Token 时返回 401，不会先发无认证请求。
- worker 只接受 GET/HEAD，按固定 origin 与 `/_matrix/client/v1/media/`（以及 `/_matrix/media/`）路径构造上游请求，拒绝其他 URL 与重定向；转发 `Range`、`If-Range`、`Accept`、`Content-Type`，保留 `206`、`Content-Range`、`Accept-Ranges`、`Content-Length` 与流式响应体，响应标记 `no-store`。
- 加密音频/视频不走 Range：仍通过官方 `EncryptedAttachment` / `Attachment` 解密为完整 Blob 后播放；加密媒体可能占用较大内存。
- Service Worker 不可用、注册失败、作用域未获授权或代理播放失败时回退到 Blob 下载；仍失败则显示加载错误，不显示空播放器。模块型 Service Worker 需要较新的浏览器；不支持时自动走 Blob 路径。

## 部署限制

- Caddy 站点块使用 `request_body { max_size 201MiB }`（210763776 字节），是整个 `https://<matrix 域名>` 站点的代理层请求体上限；超限时 Caddy 在转发前返回 413。
- nginx `client_max_body_size 201m` 只约束发往 `client:8080` 的静态客户端请求；Matrix 媒体上传由 Caddy 直接转发到 Synapse，不经过该 nginx，因此该值不参与媒体上传判定。
- Synapse `homeserver.yaml` 的 `max_upload_size: 209715200`（200 MiB）才是实际生效的 Matrix 媒体上传上限；超过时 Synapse 返回 `M_TOO_LARGE`。修改后需重新运行 `setup.sh` 生成配置并重建/重启 Synapse。
- Caddy 的 `max_size` 由 go-humanize 解析：`MB` 是十进制（1 MB = 1000000 字节），`MiB` 才是二进制。必须写 `201MiB`；`201MB` 会得到 201000000 字节，低于 Synapse 的 200 MiB 上限，导致合法附件被 Caddy 误拒。`request_body` 需要 Caddy 2.10+（2.10 中标记为实验性），升级镜像前需确认支持。
- 浏览器实际可播放的编码取决于内核（常见为 MP4/H.264/AAC 与 WebM/VP8/VP9/Opus）；编解码或容器不兼容时显示“不支持此视频格式。”，网络/解密失败仍分别显示加载或解密错误。

## 测试边界

单元测试覆盖部署基址解析（基址 URL/路径、`config.js` 解析、媒体代理路径、worker 注册脚本与作用域、worker 端点推导）、配置校验与重载、i18n 完整性、房间/消息呈现、SAS 状态机、恢复密钥校验与错误映射、附件事件呈现、房间创建校验以及登出清理顺序。真实 MAS/Synapse 登录、跨设备 SAS、密钥备份恢复和加密附件下载无法在离线环境完成，需要在目标部署上验收；测试不模拟这些网络结果。
