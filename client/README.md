# Atrium Web 客户端

`client/` 是 `/app/` 的品牌化 Web 客户端，使用 TypeScript、Vite、官方 `matrix-js-sdk` 与官方 `@matrix-org/matrix-sdk-crypto-wasm`。

## 运行与构建

```bash
cd client
npm ci
npm run typecheck
npm run test
npm run build
```

`npm run dev` 使用 `public/config.js` 的本地默认配置。生产环境由 `deploy/matrix/setup.sh` 根据 `ATRIUM_BRAND_*` 生成 `deploy/matrix/data/client/config.js`，并以只读方式挂载到 nginx 的 `/usr/share/nginx/html/config.js`。

`index.html` 只加载 `/app/config.js`；客户端读取 `window.ATRIUM_CLIENT_CONFIG`，支持 `brandName`、`logoUri`、`primaryColor`、`privacyUri`、`termsUri` 与可选的 `homeserverUrl`（默认同源）。配置缺失或非法时显示可操作错误页，不静默回退。

## 登录与加密

- 登录从 `/login` 登录流选择 `m.login.sso`，经 MAS 返回 `loginToken` 后以 `m.login.token` 换取会话；会话保存在 localStorage，SDK 同步与 Rust crypto 状态保存在 IndexedDB，并在访问令牌到期前使用官方 `/refresh` 刷新。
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
- 视频使用 `<video controls playsinline preload="metadata">` 播放；浏览器无法解码或加载格式时会清除播放器并显示“不支持此视频格式”，不会留下损坏播放器。
- 发送附件使用文件选择器，图片、音频、视频与其他文件都会按 MIME 归类；加密房间先由官方 `Attachment.encrypt` 加密后上传，上传中/成功/失败都在输入区就地显示。发送成功后刷新房间列表与时间线。
- 附件上限为 **200 MiB**（209715200 字节），超限在读取文件内容或上传前拒绝。
- “新建会话”支持名称、组织账号邀请与私密房间（创建时启用端到端加密），成功后刷新并打开新会话。

## 媒体播放与 Range

- 未加密的 `m.video` / `m.audio` 使用 `/app/media?url=<mxc>` 由 Service Worker（`/app/media-worker.js`，scope `/app/`）代理。播放器直接向该地址请求，浏览器用 `Range` 请求按需读取，视频不会整段读入内存。
- Service Worker 仅在收到页面 `postMessage` 的 Access Token 与 homeserver 后工作；Token 只保存在 worker 内存，刷新时更新、登出时清空，不写入 URL、DOM 或日志。未配置 Token 时返回 401，不会先发无认证请求。
- worker 只接受 GET/HEAD，按固定 origin 与 `/_matrix/client/v1/media/`（以及 `/_matrix/media/`）路径构造上游请求，拒绝其他 URL 与重定向；转发 `Range`、`If-Range`、`Accept`、`Content-Type`，保留 `206`、`Content-Range`、`Accept-Ranges`、`Content-Length` 与流式响应体，响应标记 `no-store`。
- 加密音频/视频不走 Range：仍通过官方 `EncryptedAttachment` / `Attachment` 解密为完整 Blob 后播放；加密媒体可能占用较大内存。
- Service Worker 不可用、注册失败或代理播放失败时回退到 Blob 下载；仍失败则显示加载错误，不显示空播放器。模块型 Service Worker 需要较新的浏览器；不支持时自动走 Blob 路径。
- nginx 为 worker 脚本设置 `no-cache`、`Service-Worker-Allowed: /app/` 与 JavaScript MIME，不改动其他静态资源缓存与 SPA 回退。

## 部署限制

- nginx `client_max_body_size` 为 `201m`，`setup.sh` 向 Synapse `homeserver.yaml` 写入 `max_upload_size: 209715200`；重新运行 setup 后生效。
- Caddy 未配置请求体上限，上传大小由 nginx 与 Synapse 共同约束。
- 浏览器实际可播放的编码取决于内核（常见为 MP4/H.264/AAC 与 WebM/VP8/VP9/Opus）；不支持时显示明确错误。

## 测试边界

单元测试覆盖配置校验、i18n 完整性、房间/消息呈现、SAS 状态机、恢复密钥校验与错误映射、附件事件呈现、房间创建校验以及登出清理顺序。真实 MAS/Synapse 登录、跨设备 SAS、密钥备份恢复和加密附件下载无法在离线环境完成，需要在目标部署上验收；测试不模拟这些网络结果。
