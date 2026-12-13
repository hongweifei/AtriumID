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
6. 渲染 appservice 注册文件、品牌落地页、客户端运行配置 `data/client/config.js`、Caddy 路由与 TLS。
7. 校验 `config.yaml`、`atrium.yaml`、`homeserver.yaml`、`appservice.yaml` 与密钥文件权限均为 0600（密钥目录 0700），不满足则终止。
8. 构建并启动 `matrix-postgres`、`mas`、`synapse`、`client`、`matrix-proxy`。

访问：

- 品牌落地页：`https://<matrix 域名>/`
- Web 客户端：`https://<matrix 域名>/app/`
- MAS：`https://<matrix 域名>/login`、`/account`
- Synapse：`https://<matrix 域名>/_matrix/client/versions`
- OIDC 上游：`https://<站点域名>/.well-known/openid-configuration`

## 品牌与用户感知

`setup.sh` 读取以下变量（均可留空）：

| 变量 | 作用 |
|---|---|
| `ATRIUM_BRAND_NAME` | 服务名称，写入 MAS `branding.service_name` 与落地页标题；默认 `Atrium` |
| `ATRIUM_BRAND_LOGO_URI` | MAS 与落地页 logo 地址；留空则不显示 |
| `ATRIUM_BRAND_POLICY_URI` / `ATRIUM_BRAND_TOS_URI` | 隐私政策与服务条款，写入 MAS 页脚与 OIDC 元数据 |
| `ATRIUM_BRAND_IMPRINT` | MAS 页脚法律声明 |
| `ATRIUM_BRAND_PRIMARY_COLOR` | 落地页与 Web 客户端主色，`#RRGGBB`，默认 `#2563eb` |
| `ATRIUM_CLIENT_HOMESERVER_URL` | 可选；Web 客户端访问的 homeserver 地址。留空时使用页面同源地址，适合经 Caddy 反向代理的默认部署 |

原生 MAS 支持的品牌项是 `service_name`、`logo_uri`、`policy_uri`、`tos_uri`、`imprint`，不支持自定义配色或隐藏协议词汇。Atrium 不覆盖 MAS 模板，因此 MAS 登录、账号与会话页面仍会出现 Matrix 术语。`/` 是 Atrium 生成的静态品牌落地页，`/app/` 是品牌化 Web 客户端；其余路径保持协议原生。

仍然保留 Matrix 原生语义的界面：

- `/_matrix/client/*` 与 `/_matrix/*` 客户端 API、`/_matrix/client/versions` 与所有 Matrix 客户端/机器人。
- MAS 的 `/login`、`/account`、设备验证、SSO 回调与 `/upstream/*`；页面文案来自 MAS 默认模板，会显示 “Matrix” 与 “Matrix ID”。`/app/` 自身不展示这些词汇，但组织账号登录流程会短暂经过 MAS 原生页面。
- OIDC discovery/JWKS 中的 `matrix_authentication_service` 声明、`urn:matrix:*` 授权类型与 Matrix 客户端使用说明。
- Matrix 用户标识 `@localpart:server`、房间别名、端到端加密与设备验证流程；这些是协议契约，不能靠品牌层隐藏。
- Synapse 联邦与 `/_synapse/*` 管理端点（仅回环暴露的部分仍按原样）。

若要求完全移除 Matrix 术语，需要维护与 MAS 版本匹配的自定义模板或改用面向用户的独立门户，并另行验收；本项目没有声称做到完全隔离。

## Web 客户端

`/app/` 由仓库根目录的 `client/` 构建，使用官方 `matrix-js-sdk` 与 Rust 加密实现（WASM 随镜像发布），不是模拟或占位界面。

- 登录：客户端读取 `/_matrix/client/v3/login` 的登录方式，发起 `m.login.sso` 并回到 `/app/?loginToken=…`，随后以 `m.login.token` 换取会话；支持刷新令牌、刷新页面恢复会话以及调用 MAS 兼容登出端点。
- 会话：按邀请、空间与普通会话分组并支持搜索，显示未读与邀请标记；时间线展示发送者、时间与消息，可加载更早消息，支持 Enter 发送、Shift+Enter 换行。
- 安全：账号菜单“安全”展示设备验证状态、发起/接受 SAS emoji 与数字验证；可输入恢复密钥调用官方 key backup 恢复 API，缺少备份时可创建恢复密钥并启用备份，密钥只展示一次并支持复制/下载。加密房间会提示未验证设备与未备份状态，不会把密文当明文，也不会向未验证设备自动发送密钥。
- 附件与邀请：支持加密/未加密的图片、文件、音频与视频附件（认证媒体下载、官方附件加解密、上传失败就地提示）；视频使用浏览器原生播放器，无法解码时明确提示不支持；邀请可接受或拒绝；“新建会话”支持名称、组织账号邀请与私密加密房间。附件上限 200 MiB，`client_max_body_size` 为 `201m`，Synapse `max_upload_size` 为 `209715200`，重新运行 `setup.sh` 后生效。Caddy 不设请求体上限，由 nginx/Synapse 约束。
- 加密：初始化 matrix-js-sdk Rust crypto 与 IndexedDB 持久化，加密房间显示明确标识；解密失败显示提示，加密未就绪时阻止发送，不会降级为明文。
- 运行时配置：nginx 在 `http://client:8080` 提供静态资源，Caddy 以 `handle_path /app/*` 转发；`setup.sh` 将 `ATRIUM_BRAND_*` 渲染为 `data/client/config.js` 并只读挂载到 `/usr/share/nginx/html/config.js`。客户端读取 `window.ATRIUM_CLIENT_CONFIG`，支持 `brandName`、`logoUri`、`primaryColor`、`privacyUri`、`termsUri` 与可选 `homeserverUrl`；配置缺失或无效时显示可操作错误页。配置中不含任何令牌或客户端密钥。
- 可访问性：键盘焦点样式、语义化地标与标签、状态播报；提供简体中文与英文，按浏览器语言初始化并记住手动切换。CSP 禁止内联脚本（仅允许加载 `/app/config.js`），WASM 使用 `'wasm-unsafe-eval'` 而非 JavaScript `eval`。

限制：

- 安全面板依赖 MAS/Synapse 提供交叉签名与 key backup；首次登录的未验证设备无法自行完成验证，需在已登录设备上进入“安全”接受/发起 SAS。真实跨设备验证与备份恢复未在离线环境执行。
- MAS 的登录选择、同意与账号页面由 MAS 默认模板渲染，其中仍会出现协议术语；若需完全隐藏，需要维护自定义 MAS 模板。
- 视频依赖浏览器解码能力；不支持的编码显示“不支持此视频格式”。媒体下载整体保存为 Blob，大视频会占用较多内存；媒体下载依赖 Synapse 认证媒体端点，旧版服务器或未启用认证媒体时会显示加载错误。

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
