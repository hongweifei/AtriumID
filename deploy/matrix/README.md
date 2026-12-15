# Matrix 融合层交付

本目录提供 MAS、Synapse 与反向代理的参考编排。账号服务器与 `syncsd` 由主 compose 提供，Matrix 层加入同一个 `atrium_default` 网络。

## 前置条件

- 显式/手工流程中主部署已启动且 `syncsd` 正在运行并监听 `127.0.0.1:8081`；容器首装自动开通会在 Matrix 收敛成功后按主 compose 的 `matrix` profile 启动 `syncsd`；`matrix-manager` 没有 profile，在 core 启动阶段即已运行。
- `atrium.env` 至少包含 `ATRIUM_ISSUER` 与 `ATRIUM_MATRIX_REDIRECT_URI`；`ATRIUM_MATRIX_AS_TOKEN`、`ATRIUM_MATRIX_HS_TOKEN`、`ATRIUM_MATRIX_ADMIN_TOKEN` 缺失时会生成并写回 `atrium.env`，已有非空值保持不变。
- 回调地址使用 MAS 形式：
  - `https://<matrix 域名>/upstream/callback/<26 位 ULID>`
  - `https://<matrix 域名>/upstream/backchannel-logout/<同一 ULID>`
- 账号服务器上 `matrix` OIDC 客户端的回调与后通道地址必须已经等于上述值。本目录的脚本只读取这些地址，不会修改账号服务器数据库、控制台或引导记录；请通过账号服务器的安装/引导配置或其官方文档支持的客户端管理方式设置并确认一致。
- TLS 证书包含站点域名与 `<matrix 域名>`；`init.sh` 与首次安装生成的自签名证书已包含两者。设置自定义 `ATRIUM_MATRIX_SERVER_NAME` 时，`setup.sh` 会用 `openssl x509 -checkhost` 校验证书 SAN，不匹配直接失败。
- 以 root 运行 `setup.sh`：MAS 数据目录需要归属 UID 65532，模板/翻译目录只读挂载。Docker 与 Docker Compose 2.24+ 可用，443 端口空闲。
- OIDC 客户端密钥来源优先级：已部署且非空的 `data/mas/secrets/oidc-client-secret` → `ATRIUM_MAS_CLIENT_SECRET_FILE`（0600 文件）→ `ATRIUM_MAS_CLIENT_SECRET` → `deploy/bootstrap.json`。现有有效密钥不会被覆盖。

## 自动开通

两个入口会调用本目录的 `control.sh apply`，由 `setup.sh` 做完整收敛：

- `deploy/first-run.sh`：安装配置成功导出到 `deploy/atrium.env` 后执行。默认 `ATRIUM_FIRST_RUN_MATRIX=auto`，仅当导出的文件有非空 `ATRIUM_MATRIX_AS_TOKEN` 且存在 `deploy/matrix/control.sh` 时触发；core 安装没有令牌，不会启动 Matrix。成功后按主 compose 的 `matrix` profile 启动 `syncsd`；`matrix-manager` 在 core 启动阶段已运行，导出后 first-run 会再做一次有界 reconcile。`0` 关闭；`ATRIUM_FIRST_RUN_MATRIX_TIMEOUT` 默认 900 秒。非 root 会打印 `sudo bash deploy/matrix/control.sh apply` 并返回非零；apply 失败同样返回非零，不会声明安装成功。
- `deploy/up.sh matrix|archive`：在 `up -d` 之后执行。默认 `ATRIUM_PROVISION_MATRIX=auto`，只有控制脚本存在且以 root 运行时才执行；否则打印警告和手动命令，不改变原有部署结果。`1` 强制收敛（缺少脚本、非 root 或 apply 失败以非零退出），`0` 关闭；`ATRIUM_PROVISION_MATRIX_TIMEOUT` 默认 900 秒。

本机管理要求 identityd 以能读取 `deploy/matrix` 并执行 `docker` / `docker compose` 的账户运行。标准 Docker 部署改由 `matrix-manager` sidecar 提供同一组 `control.sh` 命令：identityd 使用远程 `ATRIUM_MATRIX_CONTROL_URL=http://matrix-manager:8083` 与 Bearer 令牌，不挂载 Docker socket 或 deploy 目录。远程端点、本机 `control.sh` 或两者同时存在都可以启用管理；远程端点只要求 `ATRIUM_MATRIX_CONTROL_URL` 与 `ATRIUM_MATRIX_CONTROL_TOKEN` 同时存在（与 AS/HS 令牌无关），compose 已为 core 安装提供两者，因此 core 也会启用管理，可以从控制台补全 Matrix 设置后直接 enable。实现与安全边界见 `deploy/README.md` 的“Docker 控制面 sidecar”。

自动开通需要：root（MAS 数据目录必须归属 UID 65532）、Docker 与 Docker Compose 2.24+、完整的 `deploy/matrix` 目录（`control.sh`、`setup.sh`、`compose.yaml`、模板与主题）、可执行的 `setup.sh`（`control.sh` 通过 `bash` 调用，仍要求 `setup.sh` 有执行位）、可用 TLS 证书。缺少控制脚本时是明确警告而非静默跳过；强制模式下视为失败。`control.sh apply` 只收敛 Matrix 层，不会启动主 compose 的 `syncsd`。`control.sh enable` 会重跑 `setup.sh` 再启动 `syncsd`；自动开通在 `apply` 成功后只复现 enable 的主 compose 启动步骤（`--profile matrix up -d syncsd`，matrix-manager 已在 core 启动）并等待进入 `running`，避免第二次完整收敛。`up.sh` 在调用 apply 前已经按 profile 启动 `syncsd`。

## 启动

```bash
cd deploy/matrix
sudo ./setup.sh --check   # 只校验前置条件，不写文件、不启动容器
sudo ./setup.sh           # 生成/更新配置并收敛容器
```

`setup.sh` 不接受额外位置参数；`--reset-templates` 会把 `mas-templates/` 的完整模板与翻译覆盖到 `data/mas/`（默认保留已部署模板树）。

脚本会：

1. 校验 `atrium.env`（可用 `ATRIUM_ENV_FILE` 指定；缺失时直接失败，不回退其他文件）、回调 ULID、root、Docker Compose 2.24+、TLS 证书/SAN、OIDC 密钥来源与 SMTP 参数。
2. 生成或复用数据库口令、MAS/Synapse 共享密钥；OIDC 客户端密钥写入 `data/mas/secrets/oidc-client-secret`（0600），YAML 只引用 `client_secret_file`。
3. 解析应用服务令牌：`atrium.env` 优先，其次已部署的 `data/synapse/appservice.yaml`；缺失才生成。生成 Synapse 静态 `admin_token`，写入 `data/synapse/admin.token`、`homeserver.yaml` 与 `atrium.env`。令牌写入 `atrium.env` 使用临时文件 + 原子 rename（0600）。
4. 模板树仅在 `data/mas/templates` 或 `translations` 缺失、或指定 `--reset-templates` 时复制；已有树保留，避免覆盖运维修改。
5. 首次运行时用官方镜像生成 MAS 默认 `config.yaml`；每次运行都重新生成 `data/mas/atrium.yaml`（OIDC 上游、品牌、SMTP、模板路径、数据库与公开地址）。
6. 运行 `mas templates check` 校验模板树，再执行 MAS 数据库迁移。
7. 每次运行都更新 `homeserver.yaml` 的 `server_name`、`public_baseurl`、`admin_token`、`matrix_authentication_service`、appservice 路径、关闭注册与 `max_upload_size`，并渲染 appservice 注册。
8. 每次运行都重新生成客户端 `data/client/config.js`、MAS 主题、品牌落地页与 Caddy 路由。
9. 比较生成前后的配置哈希，只对配置变化（或没有应用记录）的服务执行 `--force-recreate`；再由 Compose 处理 env/compose 变化，最后 `up -d --wait` 并等待 Synapse `/health` 与 MAS `/login` 通过代理可用（最多 180 秒）。
10. 校验 `config.yaml`、`atrium.yaml`、`homeserver.yaml`、`appservice.yaml` 与密钥文件权限均为 0600（密钥目录 0700），写入 `data/.control/last-apply.env` 作为状态/漂移依据。

`setup.sh` 不会修改账号服务器数据库，也不会执行 `mas config sync`；MAS 启动时会同步 `upstream_oauth2` 的新增与修改，删除上游提供者仍需按上游文档手工执行 `mas config sync --prune`。

访问：

- 品牌落地页：`https://<matrix 域名>/`
- Web 客户端：`https://<matrix 域名>/app/`
- 账号自助服务：`https://<站点域名>/self-service/`
- MAS 模板页面：`https://<matrix 域名>/login`、`/account`、`/consent/*`、`/device/*`、`/link`、`/register`、`/recover`、`/error`
- Synapse：`https://<matrix 域名>/_matrix/client/versions`
- OIDC 上游：`https://<站点域名>/.well-known/openid-configuration`

## 控制面 `control.sh`

`control.sh` 用于已部署实例的只读状态、收敛应用、重启与日志。它要求 Docker 与 Docker Compose 2.24+；`status`/`apply` 的 stdout 只输出一个 JSON 对象，进度与错误写入 stderr。服务名只接受 `matrix-postgres`、`mas`、`synapse`、`client`、`matrix-proxy`，其他名称或含路径/分隔符的名称在执行前拒绝。脚本使用 `set -euo pipefail`、全程引号、按脚本目录解析路径，不使用 `eval`；只读取 `atrium.env`（可用 `ATRIUM_ENV_FILE` 指定）作为配置来源。

```bash
sudo ./control.sh status
sudo ./control.sh apply
sudo ./control.sh enable
sudo ./control.sh disable
sudo ./control.sh restart synapse
sudo ./control.sh logs mas --tail 200
```

### Docker 远程 sidecar `matrix-manager`

`deploy/compose.yaml` 的 `matrix-manager`（没有 profile，core 也运行）在 Alpine 容器中运行 `cmd/matrixd`，把同一组命令暴露给 distroless 的 identityd：

```http
POST /v1/<command>
Authorization: Bearer $ATRIUM_MATRIX_MANAGER_TOKEN
{"args":[...]}
```

- `args` 与脚本位置参数一致：`status`/`apply`/`enable`/`disable` 为空数组；`restart` 传一个或多个服务名；`logs` 接受 `<service>` 或 `<service> --tail <n>`（1..100000）。服务名仍只接受 `matrix-postgres`、`mas`、`synapse`、`client`、`matrix-proxy`。
- 成功时返回 200，响应体就是 `control.sh` 的 stdout（JSON 或日志原文）；失败返回 502，响应体为截断到 4 KiB 的 stderr，不返回伪造的成功 JSON。超时（status/logs 30 秒，restart 5 分钟，apply/enable/disable 15 分钟）同样返回 502 并说明超时。
- 命令不经过 shell，脚本路径固定为 `${ATRIUM_MATRIX_DEPLOY_DIR}/control.sh`，命令名、参数与服务名都在执行前校验；请求体上限 64 KiB。
- `status`/`apply`/`enable`/`disable` 执行前，把 identityd 写入的 `/var/lib/atrium/atrium.env` 原子复制到 `/deploy/atrium.env`（0600），并保留 `ATRIUM_MATRIX_MANAGER_TOKEN` 与 `ATRIUM_MATRIX_DEPLOY_ROOT`。`restart`/`logs` 不复制。env 内容不会进入日志。
- `/healthz` 不需要令牌，只表示 sidecar 进程可服务。
- 令牌不打印，也不传给 `control.sh` 子进程；脚本从复制后的 env 文件读取部署配置。

启动与检查：

```bash
cd deploy
./up.sh matrix        # core 阶段已启动 matrix-manager；这里以 matrix profile 启动 syncsd
docker compose --env-file atrium.env -f compose.yaml -f compose.postgres.yaml \
  --profile matrix up -d
docker compose --env-file atrium.env -f compose.yaml -f compose.postgres.yaml \
  ps matrix-manager
docker compose --env-file atrium.env -f compose.yaml -f compose.postgres.yaml \
  exec matrix-manager curl -fsS http://127.0.0.1:8083/healthz
```

sidecar 不发布宿主端口，只通过专用 internal 网络 `matrix-control` 供 identityd 调用。它在所有 Docker 部署（包括 core）中运行，挂载 `/var/run/docker.sock`（root 等价）、可写的 `deploy/` 目录，以及只读的仓库根 `/src`（`setup.sh` 要在容器内构建 `syncsd` 与 `client`）。任何能访问它的人都应视为宿主机管理员；不要发布端口或共享令牌。

### `status`

```json
{"configured":true,"running":true,"degraded":false,"config_hash":"<sha256>","desired_hash":"<sha256>","drift":false,"synapse_version":"","mas_version":"","services":[{"name":"mas","state":"running","health":"healthy"}],"sync_pending":0,"sync_dead_letters":0,"last_sync_at":null}
```

- `configured`：`atrium.env`、`matrix.env` 与生成的 MAS/Synapse 配置都存在。
- `running`：五个服务容器都在运行；部分运行且未全部运行时 `running=false`、`degraded=true`。
- `degraded`：全部运行时，配置漂移、容器健康检查为 `unhealthy`/`starting`，或经代理的 Synapse `/health`、MAS `/login` 探测失败；部分运行时也为 `true`。
- `config_hash`：当前生成配置（含模板树、密钥文件、`matrix.env`）的 SHA-256；未配置时为空字符串。`desired_hash`：当前期望输入（`atrium.env`、`setup.sh`、`compose.yaml`、`appservice.yaml`、模板与主题）的 SHA-256。
- `drift`：与 `data/.control/last-apply.env` 记录的上次成功 `apply` 不一致（或记录缺失）。检测漂移需要能读取 `atrium.env` 与 `deploy/matrix/data`（通常是 root）。
- `synapse_version`/`mas_version`：运行中容器镜像的 `org.opencontainers.image.version` 或 `org.label-schema.version` 标签；拿不到时为空字符串。
- `services[].state`：Docker 状态（`running`/`exited`/`created`/`restarting`/`absent` 等）；`health`：Docker 健康检查状态，没有健康检查时为 `none`。
- `sync_pending`/`sync_dead_letters`/`last_sync_at`：读取 `syncsd` 在 `127.0.0.1:8081/metrics` 暴露的 `atrium_sync_backlog`、`atrium_sync_dead_letters_total`、`atrium_sync_last_success_timestamp_seconds`。仓库没有账号服务器状态 API；指标不可用时分别回退为 `0`/`0`/`null`。`sync_dead_letters` 是 syncsd 启动以来的死信写入计数（累计，不是当前死信表条数），重启后归零。

### `apply`

运行 `setup.sh`（root），然后输出：

```json
{"changed":["mas"],"recreated":["mas"],"config_hash":"<sha256>","health":[{"name":"mas","state":"running","health":"healthy"}]}
```

- `changed`：配置哈希相对上次成功应用已变化的服务；首次部署或缺少应用记录时会保守重建 MAS/Synapse/client/proxy。
- `recreated`：本次实际容器 ID 发生变化的服务；未变化的部署返回两个空数组。
- `health`：应用后的逐服务状态数组。
- 对未变化的部署重复执行应保持 `changed=[]`、`recreated=[]`，`config_hash` 不变。

### `enable` 与 `disable`

```bash
sudo ./control.sh enable
# {"enabled":true,"services":["syncsd","matrix-postgres","mas","synapse","client","matrix-proxy"]}

sudo ./control.sh disable
# {"enabled":false,"services":["syncsd","matrix-postgres","mas","synapse","client","matrix-proxy"]}
```

- `enable`：校验主部署文件与 `ATRIUM_ENV_FILE`，以 root 先运行 `setup.sh --check`，通过后再运行 `setup.sh`，然后执行
  `docker compose --env-file ../atrium.env -f ../compose.yaml -f ../compose.postgres.yaml --profile matrix up -d syncsd`，
  并在 30 秒内确认 `syncsd` 进入 `running`。启动 `syncsd` 的命令有 300 秒上限。
  `ATRIUM_ENV_FILE` 必须指向 `deploy/atrium.env`；主 compose 的 `syncsd` 固定从该文件读取环境。
- `disable`：停止主 compose 的 `syncsd`，再停止 Matrix compose 的五个服务（`matrix-postgres`、`mas`、`synapse`、`client`、`matrix-proxy`），每步有 120 秒上限。只执行 `stop`，不删除容器数据卷、`data/`、密钥或 `atrium.env`；Matrix 尚未配置时只停止 `syncsd` 并在 `services` 中只列出它。
- 两个命令都幂等；重复执行不会创建或删除持久数据。Docker/Compose 不可用时返回非零并给出明确错误，stdout 不输出伪造的成功 JSON。
- `status`/`apply` 的服务集合仍只包含五个 Matrix 服务；`enable`/`disable` 额外报告 `syncsd`。

### `restart` 与 `logs`

`restart <服务...>` 只对允许列表中的服务执行 `docker compose restart`。`logs <服务> --tail <n>` 接受 1..100000 的整数，不支持的参数会报错。两者失败时返回非零，stdout 不保证 JSON。

`control.sh` 与 `setup.sh` 都不会打印令牌、OIDC 客户端密钥或 SMTP 密码。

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

`setup.sh` 用 `ATRIUM_BRAND_*` 生成 `data/atrium/mas-brand.css` 并复制受控账号脚本；两者由 Caddy 以 `/_atrium/*` 静态提供。`/` 是 Atrium 的静态品牌落地页，“账号管理”指向账号服务器的 `/self-service/`；`/app/` 是品牌化 Web 客户端。品牌、客户端配置、落地页与 MAS 主题在每次 `apply` 时重新生成，变化会触发对应容器重建。

### SMTP

`ATRIUM_SMTP_HOST` 非空时，`setup.sh` 把以下变量写入 `data/mas/atrium.yaml` 的 `email` 段（`transport: smtp`）；为空时整段省略，MAS 使用默认 `blackhole`，不会启用邮件。这些值是管理控制台 SMTP 设置写入 `atrium.env` 的镜像，供 MAS 收敛读取；日常修改应通过管理控制台“应用配置”，手工环境变量仅用于镜像或首次迁移：

| 变量 | 说明 |
|---|---|
| `ATRIUM_SMTP_HOST` | SMTP 主机；留空即关闭邮件 |
| `ATRIUM_SMTP_PORT` | 端口，默认 `587`，必须是 1..65535 |
| `ATRIUM_SMTP_TLS` | `starttls`、`tls` 或 `plain`，默认 `starttls` |
| `ATRIUM_SMTP_USERNAME` / `ATRIUM_SMTP_PASSWORD` | SMTP 认证；`plain` 模式不允许用户名 |
| `ATRIUM_SMTP_FROM` | 发件人；启用 SMTP 时必填 |

SMTP 密码只写入 0600 的 `data/mas/atrium.yaml`，不会打印到 stdout/stderr，也不会进入客户端配置或落地页。

### 令牌

`ATRIUM_MATRIX_AS_TOKEN`、`ATRIUM_MATRIX_HS_TOKEN` 与 `ATRIUM_MATRIX_ADMIN_TOKEN` 的已有值保持稳定；缺失时才生成。写入 `atrium.env` 使用同目录临时文件、`chmod 0600` 与原子 rename。若本次运行新生成或改变了令牌，主 compose 中的 `syncsd`/`identityd` 仍持有启动时的旧环境，需要由部署方重启这两个服务；本目录的 `control.sh` 只管理 Matrix compose。

`ATRIUM_MATRIX_MANAGER_TOKEN` 是 Docker `matrix-manager` sidecar 的独立 Bearer 令牌，不参与 Matrix 服务配置，缺失时同样由 `setup.sh` 生成（`openssl rand -base64 32`）并原子写回 `atrium.env`；`init.sh`、`up.sh` 与 `first-run.sh` 会在启动 compose 前确保它存在。轮换后必须重建 `matrix-manager` 与 `identityd`，两者使用同一个值。

### 直连上游提供者 `ATRIUM_MAS_UPSTREAMS`

默认的 upstream provider 始终存在且排在第一位：账号服务器（`matrix` OIDC 客户端）。设置 `ATRIUM_MAS_UPSTREAMS` 为非空 JSON 数组后，`setup.sh` 保留默认 provider，并把数组中的 provider 按顺序追加在它后面：

```bash
ATRIUM_MAS_UPSTREAMS='[
  {
    "id": "01H8PKNWKKRPCBW4YGH1RWV279",
    "issuer": "https://idp.example.com",
    "human_name": "公司身份提供方",
    "client_id": "atrium-mas",
    "client_secret": "…",
    "scope": "openid profile email",
    "discovery_mode": "oidc"
  }
]'
```

| 字段 | 必需 | 说明 |
|---|---|---|
| `id` | 是 | 26 位 ULID（Crockford Base32）；用于 `client_secret_file: /data/secrets/upstream-<id>`；不能与默认 provider ID 重复，数组内重复或非法直接失败 |
| `issuer` | 是 | 绝对 `https` URL，必须有主机名；不允许用户信息、查询串或片段 |
| `human_name` | 是 | 登录页显示名 |
| `client_id` | 是 | 上游 OIDC client id |
| `client_secret` | 是 | 写入 `data/mas/secrets/upstream-<id>`（0600），从不打印 |
| `scope` | 否 | 默认 `openid profile email offline_access` |
| `discovery_mode` | 否 | 仅支持 `oidc` 或 `insecure`；省略时使用 MAS 默认值。`disabled` 需要手工 endpoints，`setup.sh` 不采集也不支持，会直接拒绝 |

`setup.sh` 用一个 `docker run --rm -i -v "$DIR:/work" python:3-alpine` 解析 JSON、写入密钥并输出**追加**的 provider YAML；另有同样的只读调用用于 `--check`。默认账号服务器 provider 的 YAML 仍由 shell 生成并保持第一位，每个自定义 provider 都保留：

- `token_endpoint_auth_method: client_secret_basic`
- `on_backchannel_logout: logout_all`
- `claims_imports`：`preferred_username` 映射 localpart（require），`name`/`email` 映射显示名与邮箱（suggest）

无效 JSON、非数组、缺少字段、非法/重复 `id`、非绝对 https 或带用户信息/查询/片段的 `issuer`、`discovery_mode: disabled` 或含换行的 `client_secret` 会以非零退出并说明第几项；不会写入 `atrium.yaml`。空字符串、未设置或 `[]` 只生成默认账号服务器 provider。默认 provider 的 `ATRIUM_MAS_DISCOVERY_MODE` 同样只接受 `oidc` 或 `insecure`。

密钥文件由 `data/mas/secrets/.upstreams.managed` 记录管理范围。删除 provider 后，后续 apply 只删除该清单中列出的 `upstream-<id>`；不在清单中的其他密钥不会删除。上游密钥变化计入配置哈希，会触发 MAS 重建。

> **架构警告**：`ATRIUM_MAS_UPSTREAMS` 中的直连 provider 由 MAS 直接完成登录，**绕过账号服务器的 MFA、SCIM 同步与租户/策略判定路径**。这样登录的用户直接由 MAS/Synapse 创建或关联，不会经过账号服务器的策略、SCIM 供应、会话与审计链路。除非明确接受这一边界，生产环境应保持默认的单一账号服务器 provider。

### MAS 模板定制

固定的 MAS 镜像为 `1.31.0`（`sha256:6010a050…`），完整 `templates/` 与 `translations/` 已纳入 `deploy/matrix/mas-templates/`。来源、revision、许可与升级步骤见 `deploy/matrix/mas-templates/SOURCE.md`；这些上游文件的实际许可为 **AGPL-3.0-only OR LicenseRef-Element-Commercial**（不是 Apache-2.0），完整 AGPL 文本在同目录 `LICENSE`。

`setup.sh` 仅在 `data/mas/templates` 或 `data/mas/translations` 缺失，或显式传入 `--reset-templates` 时，把完整模板树复制到这两个目录，目录 0755、文件 0644，并随 `data/mas` 归属 UID 65532；默认保留已部署树，运维修改不会被静默覆盖。Compose 以 `65532:65532` 运行 MAS，并把两个目录再次只读挂载。配置文件保持 0600、归属 65532。启动前执行 `mas templates check`，缺失模板、Jinja 错误或翻译键错误会直接终止部署；升级 `mas-templates/` 后请使用 `--reset-templates` 重新部署，或手工合并。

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

- `mas templates check` 对完整模板/翻译树通过（固定镜像 1.31.0）。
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
- MAS 模板与 `mas-templates/` 按 1.31.0 固定；升级镜像时必须重新提取完整模板/翻译、重新应用 Atrium 修改、更新 `UPSTREAM-MANIFEST` 并运行 `mas templates check`。账号 React 文案映射同样按 1.31.0 固定。更新 `mas-templates/` 后使用 `setup.sh --reset-templates` 才会覆盖已部署模板树。
- 视频依赖浏览器解码能力；不支持的编码显示“不支持此视频格式”。媒体下载整体保存为 Blob，大视频会占用较多内存；媒体下载依赖 Synapse 认证媒体端点，未启用认证媒体时会显示加载错误。

## 请求体上限与媒体上传

Matrix 媒体上传（`/_matrix/*`）经 Caddy 直接转发到 Synapse，不经过 `client` 容器的 nginx。相关限制共有三层：

| 层级 | 配置位置 | 值 | 实际作用范围 |
|---|---|---|---|
| Caddy（`matrix-proxy`） | `data/Caddyfile` 中站点块的 `request_body { max_size 201MiB }` | 201 MiB（210763776 字节） | 整个 `https://<matrix 域名>` 站点的请求体硬上限，`Content-Length` 超限时在转发前直接返回 413 |
| nginx（`client`，仅静态站点） | `client/nginx.conf` 的 `client_max_body_size 201m` | 201 MiB（210763776 字节） | 只约束发往 `client:8080` 的 `/app/*` 请求；媒体上传不经过该容器，因此该值不参与 Matrix 媒体上传判定 |
| Synapse | `data/synapse/homeserver.yaml` 的 `max_upload_size` | 209715200 字节（200 MiB） | 真正的 Matrix 媒体上传上限；超过时 Synapse 返回 `M_TOO_LARGE` |

实际决定 Matrix 媒体上传大小的是 **Synapse 的 `max_upload_size`**。Caddy 与 nginx 的 201 MiB 都略高于 200 MiB，只作为代理层保护，并留出请求头/协议开销余量，避免代理层先于 Synapse 拒绝客户端允许的 200 MiB 文件。

注意 Caddy `request_body` 的 `max_size` 由 go-humanize 解析，`MB` 是十进制（1 MB = 1000000 字节），`MiB` 才是二进制。写成 `201MB` 会得到 201000000 字节，反而低于 Synapse 的 209715200，导致客户端允许的 200 MiB 文件被 Caddy 以 413 拒绝；因此这里使用 `201MiB`。该指令要求 Caddy 2.10.0 或更高版本，并在 2.10 中标记为实验性；`compose.yaml` 使用 `caddy:2-alpine`，升级或更换镜像前应确认版本支持。

修改 `max_upload_size` 后，重新执行 `setup.sh`（或 `control.sh apply`）重新生成 `homeserver.yaml`；脚本会检测配置变化并重建 Synapse，然后等待健康。等价命令：

```bash
sudo ./control.sh apply
```

只重启 `matrix-proxy` 或只改客户端显示上限不会改变服务端上传限制。Caddy 配置变更则需要重建 `matrix-proxy` 容器；修改 `client/nginx.conf` 需要重新构建 `client` 镜像。

## 生产要求

- 证书必须由 MAS 信任的 CA 签发；自签名证书必须把 CA 证书挂载进 MAS，并设置 `SSL_CERT_FILE`。`ATRIUM_MAS_DISCOVERY_MODE=insecure` 仅用于隔离测试。
- 反向代理只暴露 443，未暴露联邦 8448；需要联邦时另行配置。
- MAS 已以 UID 65532 运行，`data/mas` 由 `setup.sh` 归属 65532，配置/密钥 0600；Synapse 参考编排仍以 root 运行以读取其 0600 配置，若改为非 root 必须同步调整 `data/synapse` 属主与权限。
- OIDC 客户端密钥优先使用已部署且非空的 `data/mas/secrets/oidc-client-secret`，其次 `ATRIUM_MAS_CLIENT_SECRET_FILE`、`ATRIUM_MAS_CLIENT_SECRET`、`deploy/bootstrap.json`；现有有效密钥不会被覆盖。环境变量会被子进程继承，仅作兼容。
- MAS 数据目录、数据库备份、升级与回滚由部署方负责；本目录独立于账号服务器快照。
- MAS 上游账号导入、Matrix 客户端登录与后通道登出应在目标网络完成验收。

## 运维

```bash
sudo ./control.sh status
sudo ./control.sh apply
sudo ./control.sh enable
sudo ./control.sh disable
sudo ./control.sh restart mas
sudo ./control.sh logs mas --tail 200
```

`control.sh apply` 等价于以 root 运行 `setup.sh` 后读取本次应用记录；未变化的部署不会重建容器。直接手工执行 `docker compose` 仍可用，但不会更新 `data/.control/last-apply.env`，下一次 `status` 会把相关配置视为漂移。

本目录脚本**不执行** `mas config sync`。MAS 启动时会自行同步 `upstream_oauth2` 的新增与修改；删除上游提供者需要按上游文档手工执行 `mas config sync --prune`，本仓库未自动化该步骤，也不声称控制台可以编辑 OIDC 回调。

`setup.sh`/`control.sh` 不使用 `eval`，不打印密钥，服务名使用固定允许列表。配置与密钥位于 `data/`，不得提交版本库。`data/mas/secrets/oidc-client-secret`、`data/mas/secrets/synapse-secret`、`data/mas/atrium.yaml`、`data/synapse/homeserver.yaml` 与 `data/synapse/admin.token` 必须保持 0600；`data/.control/last-apply.env` 为 0644，只包含配置哈希、服务名与时间戳，不含原始密钥。
