# 部署

## 容器首次安装

不需要预先准备 `atrium.env`：

```bash
cd deploy
./first-run.sh
```

脚本生成 `deploy/.env` 中的数据库口令与安装令牌，启动 PostgreSQL 与账号服务器，并打印带令牌的安装地址。数据库连接串会在安装页预填。安装页写入命名卷 `atrium-data`，完成后账号服务器转入 8443。远程服务器必须使用日志中的一次性令牌，安装完成后安装端口在数分钟内关闭。

默认行为仍为内置 PostgreSQL。若 `.env` 或进程环境中已预置 `ATRIUM_DEFAULT_DATABASE_URL`（`libsql://`、`file:` 或本地路径），脚本按该地址选择后端，跳过 `compose.postgres.yaml` 与 `postgres` 等待，并直接把数据库地址交给安装页；远程 `libsql://` 必须同时提供 `ATRIUM_DATABASE_AUTH_TOKEN`。本地 libSQL 文件必须位于命名卷 `atrium-data` 的容器路径 `/var/lib/atrium` 下，例如 `ATRIUM_DEFAULT_DATABASE_URL=file:/var/lib/atrium/atrium.db`；协议未知或路径不在该卷内时脚本立即失败。

远程安装界面不再接受明文令牌。`first-run.sh` 会在 `deploy/secrets/setup/` 生成仅用于首次安装的自签名证书与私钥，并通过 `.env` 中的 `ATRIUM_SETUP_TLS_CERT_FILE`/`ATRIUM_SETUP_TLS_KEY_FILE` 挂载给容器，因此默认容器首装直接使用 `https://<地址>:8090/?token=…`，浏览器会提示自签名证书。安装完成后该端口关闭，站点证书仍由安装向导生成。

需要更换证书或由反向代理终止 TLS 时，可在 `.env` 中改用自定义证书路径，或设置 `ATRIUM_SETUP_TLS_REVERSE_PROXY=true` 显式确认代理存在。已有任一证书配置时脚本不会覆盖；未配置证书且未确认代理时，远程模式拒绝启动并输出错误。

`compose.yaml` 使用了 `env_file.required: false`，需要 Docker Compose 2.24 及以上。首次安装与显式配置不能同时使用同一个数据卷；已有 `atrium.env` 时使用 `./up.sh`。

首次安装会先启动 core compose（包含无 profile 的 `matrix-manager`），导出 `deploy/atrium.env` 后再对 sidecar 做一次有界 `up -d matrix-manager` 校验。选择 Matrix 后，`first-run.sh` 还会自动开通 Matrix 层：默认 `ATRIUM_FIRST_RUN_MATRIX=auto`，仅当导出的文件含非空 `ATRIUM_MATRIX_AS_TOKEN` 且存在 `deploy/matrix/control.sh` 时，以 root 运行 `bash deploy/matrix/control.sh apply`（默认最多等待 900 秒），成功后按主 compose 的 `matrix` profile 启动 `syncsd`。该流程需要 root、Docker Compose 2.24+ 与完整的 `deploy/matrix` 目录；以非 root 运行时会打印 `sudo bash deploy/matrix/control.sh apply` 并返回非零。`ATRIUM_FIRST_RUN_MATRIX=0` 可关闭自动开通；`ATRIUM_FIRST_RUN_MATRIX_TIMEOUT` 调整超时秒数。core 安装没有 Matrix 令牌，不会启动 Matrix，但 sidecar 可用于之后从控制台启用。

未自动开通或需要归档时，再启动对应 profile；`syncsd` 与 `archiver` 会等待命名卷中的初始化标记（libSQL 部署省略 `compose.postgres.yaml`）：

```bash
# 仅当 first-run 未自动开通 Matrix 时：
sudo bash deploy/matrix/control.sh apply
docker compose --env-file atrium.env -f compose.yaml -f compose.postgres.yaml --profile matrix up -d
# 归档参与者：
docker compose --env-file atrium.env -f compose.yaml -f compose.postgres.yaml --profile matrix --profile archive up -d
```

## 数据库选择

数据库后端完全由 `ATRIUM_DATABASE_URL` 的协议决定，`init.sh`、`up.sh`、`first-run.sh`、备份、恢复与升级脚本使用同一判断规则：

| 配置值 | 后端 | 适用场景与要求 |
|---|---|---|
| `postgres://…`、`postgresql://…` | PostgreSQL（默认） | 加载 `compose.postgres.yaml` 并等待 `postgres`；连接串也可指向外部受管 PostgreSQL，此时内置服务不承载数据，`POSTGRES_PASSWORD` 仍用于该服务的初始化变量校验 |
| `libsql://<主机>` | 远程 Turso/libSQL | 多节点或无需自建数据库的中小部署；必须设置 `ATRIUM_DATABASE_AUTH_TOKEN`，地址不得携带查询参数 |
| `file:/var/lib/atrium/atrium.db` 或 `/var/lib/atrium/atrium.db` | 本地 libSQL/SQLite 文件 | 单机、小规模部署；Docker 中必须位于持久化命名卷 `atrium-data` 的 `/var/lib/atrium` 目录下 |

归档参与者复用同一数据库连接，配置必须与主连接一致：

```dotenv
# 本地 libSQL 文件（Docker 持久化卷路径）
ATRIUM_DATABASE_URL=file:/var/lib/atrium/atrium.db
ATRIUM_ARCHIVER_DATABASE_URL=file:/var/lib/atrium/atrium.db

# 远程 Turso
ATRIUM_DATABASE_URL=libsql://atrium-example.turso.io
ATRIUM_DATABASE_AUTH_TOKEN=<访问令牌>
ATRIUM_ARCHIVER_DATABASE_URL=libsql://atrium-example.turso.io
ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN=<访问令牌>
```

- `init.sh` 在未提供 `ATRIUM_DATABASE_URL` 时保持原 PostgreSQL 生成行为；提供 `libsql://`、`file:` 或本地路径时不再生成未使用的 `POSTGRES_PASSWORD`，并把归档连接与令牌写入同一份 `atrium.env`。
- `up.sh` 仅在 PostgreSQL 配置下加载 `compose.postgres.yaml` 并等待 `postgres`；libSQL 配置跳过内置数据库服务，直接启动 `identityd` 并完成数据库初始化与租户初始化。
- 本地 libSQL 文件位于 `atrium-data:/var/lib/atrium`；`permissions` 服务在每次启动前把该卷递归归属为 `65532:65532`，`identityd`、`syncsd` 与 `archiver` 共享该卷与同一份 `atrium.env`。
- `libsql://` 缺少令牌、`file:` 路径越出 `/var/lib/atrium`、协议未知或归档连接与主连接不一致时，部署脚本立即以非零状态退出，不进行静默回退。
- 本地 libSQL 为单写者模型，事务开始即获取写锁；长事务会阻塞其他写入，应用层应保持事务短小。本地文件部署只支持单节点；多节点共享状态应使用 PostgreSQL 或远程 Turso/libSQL。

备份、恢复与升级按后端区分：PostgreSQL 继续使用 `pg_dump`/`psql`，产物为 `database.sql.gz`；本地 libSQL 在停止写入服务后打包数据库与 WAL/SHM（Docker 产物 `database.db.tar.gz`），原生部署优先使用 `sqlite3 .backup`（`database.db.gz`）；远程 `libsql://` 由 Turso 托管备份与恢复，本地脚本会明确拒绝。

数据库结构以 `schema/postgres.sql` 与 `schema/libsql.sql` 的最新结构为唯一事实来源。`identityd serve`、`identityd bootstrap`、`syncsd` 与安装流程会自动执行结构对账：空数据库应用完整结构；已有数据库按实际状态自动补齐安全增量，包括缺失表、可空或带默认值的列、索引、触发器、PostgreSQL 函数与幂等种子行，并保留现有数据。删除列或表、类型与约束变更等破坏性差异会快速失败并给出具体人工操作清单，不提供破坏性自动执行开关。可使用 `identityd schema plan` 只读诊断，`identityd schema apply` 仅执行安全增量；完整差异见 [`docs/database.md`](../docs/database.md)。

## 配置边界

`atrium.env` 只保存引导、进程、秘密、安装、部署拓扑、Matrix 部署集成与归档进程所需的值：数据库连接与访问令牌、TLS 与签名密钥、字段密钥、管理令牌摘要、安装令牌、Matrix 服务地址与令牌镜像、控制面令牌以及归档参与者配置。

SMTP、第三方登录、上游 OIDC、口令与会话策略、令牌生命周期、速率限制、WebAuthn、注册租户、默认语言、可信代理与 CORS、审计与归档保留、同步参数、JML 重放窗口与安全告警等运行时设置在管理控制台“应用配置”中维护，保存在数据库 `app_setting`。首次启动会把目录中缺失且旧环境仍提供的项补种一次，用于已有部署迁移；已有数据库行始终优先，此后环境变量不再覆盖数据库。Matrix 与 SMTP 的镜像值会同步写入 `atrium.env`，仅供 deploy/matrix、MAS 与 Compose 读取，账号服务器与同步服务运行时以数据库为准。完整键目录见 [`docs/database.md`](../docs/database.md)。

## 显式配置部署

Linux 原生服务：见 `deploy/linux.md`，使用 systemd 单元，不需要 Docker。

Windows 服务器：见 `deploy/windows.md`，使用原生服务，不需要 Docker 与 bash。

Linux 容器部署的图形界面：`./gui.sh` 在浏览器中完成环境检查、选项填写、执行与结果查看，与命令行流程等价。

```bash
cd deploy
./gui.sh
```

界面默认只监听 `127.0.0.1:8090`，启动后自动打开浏览器。使用 `./bin/atrium-install --expose --token <令牌> --tls-cert <证书> --tls-key <私钥>` 可显式开启远程安装；也可以用 `--tls-reverse-proxy` 确认由反向代理终止 TLS。首次运行若没有 `bin/atrium-install`，需要本机具备 Go 工具链；也可以先执行 `make build-installer`，或把构建好的二进制放到 `bin/`。安装选项覆盖部署方式、站点域名、自签名或上传证书、管理员，以及 Matrix 与归档参数；执行阶段实时显示脚本输出，完成后显示控制台地址、租户标识、管理员账号与初始口令，并提供 `bootstrap.json` 下载。检测到现有 `atrium.env` 时沿用数据库口令与签名密钥，只更新站点与集成参数。自签名证书在站点域名变化时自动重新生成；上传证书会覆盖现有证书。

命令行方式一条命令完成：生成密钥与最小配置、启动数据库、初始化数据库与租户管理员、启动服务。Matrix 融合层参考编排见 `deploy/matrix/README.md`。

显式配置模式（`compose.env.yaml`）把 `deploy/atrium.env` 以 **rw** 挂载给 identityd，以便保存控制台产生的 Matrix 与 SMTP 镜像值及部署级安装配置；否则以 UID 65532 运行的非 root 进程无法写回这些部署产物。`up.sh` 启动前会执行 `chmod 600` 并尽力 `chown 65532:65532`；修改属主需要 root，非 root 运行时 `up.sh` 继续但控制台可能无法写回镜像值。此后在宿主机直接编辑该文件也需要 root 或 UID 65532 的权限；`syncsd`/`archiver` 的挂载仍是只读。

```bash
cd deploy
./up.sh
cat bootstrap.json
```

`bootstrap.json` 权限为 0600，包含管理员初始口令与客户端密钥，只在创建时出现一次，请立即转存到密码管理器。

## 三种模式

| 命令 | 启动内容 | 额外需要 |
|---|---|---|
| `./up.sh` | 数据库（PostgreSQL 或已配置的 libSQL）、账号服务器与 Matrix 控制面 sidecar | 无 |
| `./up.sh matrix` | 增加同步服务与 Matrix 控制面，并自动收敛 Matrix 层 | Matrix 令牌、MAS 回调地址、root、完整 `deploy/matrix` |
| `./up.sh archive` | 增加同步服务、Matrix 控制面与归档参与者，并自动收敛 Matrix 层 | 归档账号令牌、root、完整 `deploy/matrix` |

`up.sh` 只读取 `deploy/atrium.env`。文件不存在时自动生成，之后可以手工修改再重新执行。

本机控制面还要求 identityd 进程能读取 `deploy/matrix` 目录并执行 `docker` / `docker compose`；容器编排不会把该目录挂进 identityd，因此 Docker 部署默认关闭本机管理，标准路径是独立 sidecar 控制面（或配置远程 `ATRIUM_MATRIX_CONTROL_URL`）。本机 control.sh 存在时，core 安装也可启用管理，AS/HS 令牌由 enable 流程生成。

Matrix/归档模式下，`up.sh` 在 `up -d` 之后以当前（应为 root）用户调用 `bash deploy/matrix/control.sh apply` 一次，由 `setup.sh` 收敛 MAS/Synapse 层。自动收敛默认 `ATRIUM_PROVISION_MATRIX=auto`：只有控制脚本存在且以 root 运行时才执行；否则打印警告与手动命令，不影响原有部署。`ATRIUM_PROVISION_MATRIX=1` 强制要求收敛（缺少脚本、非 root 或 apply 失败会以非零退出），`0` 关闭。`ATRIUM_PROVISION_MATRIX_TIMEOUT` 默认 900 秒。失败时 `up.sh` 打印 `sudo bash deploy/matrix/control.sh apply` 并以非零退出，不会声称部署完成。

## 启用 Matrix

Matrix 集成值在管理控制台维护，并由部署集成镜像写入 `atrium.env` 供 `deploy/matrix`、MAS 与 Compose 读取。首次开通前也可以在 `atrium.env` 中预先填写以下镜像值：

```
ATRIUM_MATRIX_AS_TOKEN=…
ATRIUM_MATRIX_HS_TOKEN=…
ATRIUM_MATRIX_REDIRECT_URI=https://matrix.example.com/oidc/callback
# 可选
ATRIUM_MATRIX_BACKCHANNEL_URI=https://matrix.example.com/oidc/backchannel-logout
ATRIUM_MATRIX_ADMIN_TOKEN=…
```

然后执行 `./up.sh matrix`。同步服务会在 127.0.0.1:8081 提供应用服务回调。`up.sh` 以 root 运行时会调用一次 `bash deploy/matrix/control.sh apply` 收敛同机的 MAS/Synapse/代理层（默认 `ATRIUM_PROVISION_MATRIX=auto`；未以 root 运行或缺少控制脚本时会打印警告与手动命令）。Matrix 层就绪后不再需要手工把 `appservice.yaml` 注册到同机 Synapse；只有外部 Synapse 部署才需手工注册 `deploy/matrix/appservice.yaml` 或图形化生成的 `deploy/matrix/appservice.rendered.yaml`。

图形化部署在填写两个服务令牌后会生成 `deploy/matrix/appservice.rendered.yaml`，其中占位符已替换为真实令牌，服务器名称也已按填写值渲染，可直接注册到 Synapse。数据库默认使用简单模式：填写地址、端口、管理员账号与口令后自动创建 `atrium` 数据库；需要自定义连接参数、远程 `libsql://` 地址与访问令牌或本地 libSQL 文件路径时切换到高级模式。

### Docker 控制面 sidecar

标准 Docker 部署中的 identityd 是 distroless 镜像，既没有 `deploy/matrix/control.sh`，也没有 Docker CLI，因此不能直接执行 Matrix 管理命令。`compose.yaml` 的 `matrix-manager` 服务承载这些操作。它**没有 profile**，所以 `./up.sh`（core）与 `first-run.sh` 的初次安装都会启动它；`syncsd` 仍然只在 `matrix` profile 下启动。

core 安装只有账号服务器时，sidecar 已运行但 `control.sh status` 返回 `configured=false`。导出 `atrium.env` 后，在管理控制台保存 Matrix 设置并点击启用，identityd 会调用 `/v1/enable`：sidecar 先把命名卷中的 `atrium.env` 复制到部署路径，再执行 `control.sh enable`，因此可以从纯 core 安装开通 Matrix。

- identityd 通过 `ATRIUM_MATRIX_CONTROL_URL=http://matrix-manager:8083` 与 `ATRIUM_MATRIX_CONTROL_TOKEN` 调用 sidecar；sidecar 以 Bearer 令牌保护 `/v1/{status,apply,restart,logs,enable,disable}`，每条命令直接执行 `control.sh`（不经过 shell），并按命令限时（status/logs 30 秒，restart 5 分钟，apply/enable/disable 15 分钟）。
- 不发布任何宿主端口，只加入专用的 internal 网络 `matrix-control`（与 identityd 共享，不路由到宿主机或公网）；identityd 与 matrix-manager 之间没有 `depends_on`。identityd 先启动不影响 core 使用，管理控制台在 sidecar 健康前会收到控制面错误；反向依赖（sidecar 依赖 identityd）会形成启动环，因为 `apply/enable` 可能重建 identityd。
- 令牌由 `init.sh`、`up.sh` 与 `first-run.sh` 自动生成到 `atrium.env` 的 `ATRIUM_MATRIX_MANAGER_TOKEN`（首次 `control.sh apply` 也会补生成），与 `ATRIUM_MATRIX_ADMIN_TOKEN` 不共用。matrixd 启动时拒绝空令牌；轮换令牌需同时重建 matrix-manager 与 identityd：

  ```bash
  cd deploy
  # 写入新令牌后
  docker compose --env-file atrium.env -f compose.yaml -f compose.postgres.yaml \
    up -d --force-recreate matrix-manager identityd
  ```

- 远程管理在 `ATRIUM_MATRIX_CONTROL_URL` 与 `ATRIUM_MATRIX_CONTROL_TOKEN` 同时存在（URL 为绝对 http(s) 地址）时自动启用，与 AS/HS 令牌无关（`ATRIUM_MATRIX_MANAGE` 留空即可，显式值优先）。`compose.yaml` 已把 URL 固定指向 `http://matrix-manager:8083`，令牌由 `init.sh`/`up.sh`/`first-run.sh` 生成，因此 core 安装也会构造管理器：控制台补全 Matrix 设置后可直接 enable，AS/HS 令牌由 enable 流程生成。需要显式关闭时在 `atrium.env` 写 `ATRIUM_MATRIX_MANAGE=false`。
- 状态类命令执行前，sidecar 会把 identityd 写入的 `/var/lib/atrium/atrium.env`（命名卷）复制到 `/deploy/atrium.env`（`0600`，原子替换），并保留 `ATRIUM_MATRIX_MANAGER_TOKEN` 与 `ATRIUM_MATRIX_DEPLOY_ROOT`；`restart`/`logs` 不做复制。文件内容不会写入日志。
- `first-run.sh` 在 `.env` 中先生成令牌/部署路径，所以 core compose 首次启动时 matrix-manager 已拿到正确环境；导出 `atrium.env` 后会再做一次有界 `up -d matrix-manager`。之后不需要重建 sidecar：它每次 `status`/`enable`/`apply` 都会重新读取命名卷中的 env。

> **安全警告**：matrix-manager 在所有 Docker 部署（包括只有账号服务器的 core）中运行，并挂载 `/var/run/docker.sock`，等价于宿主机 root 权限；它还可写整个 `deploy/` 目录（`control.sh`/`setup.sh` 需要 `compose.yaml`、`secrets/` 与 `matrix/data/`），并只读挂载仓库根到 `/src` 以便在容器内构建 `syncsd` 与 `client`。该服务只应在内部网络运行，绝不能发布端口或把令牌写入镜像、日志或版本库。任何能调用它的人都应视为宿主机管理员。若不需要从控制台启用 Matrix，可停止该服务（`docker compose ... stop matrix-manager`），但随后控制台的 Matrix 开关会报控制面不可用。

路径一致性：`control.sh` 生成或调用的 Matrix compose 使用 `./data` 等相对卷，宿主机 Docker 守护进程按绝对路径解析。`init.sh`/`up.sh`/`first-run.sh` 会把 `deploy` 目录的绝对路径写入 `ATRIUM_MATRIX_DEPLOY_ROOT`，sidecar 以同一路径挂载；`compose.yaml` 的默认值是 `/deploy`。如果手工执行 compose 且部署目录不在 `/deploy`，必须显式设置该变量，否则容器会按错误路径创建数据目录：

```bash
ATRIUM_MATRIX_DEPLOY_ROOT=/opt/atrium/deploy \
  docker compose --env-file atrium.env -f compose.yaml -f compose.postgres.yaml \
  --profile matrix up -d
```

只检查 sidecar（不发布端口）：

```bash
docker compose --env-file atrium.env -f compose.yaml -f compose.postgres.yaml \
  exec matrix-manager curl -fsS http://127.0.0.1:8083/healthz
```

镜像 `deploy/matrix/Dockerfile.manager` 使用 Alpine，安装 `bash`、`docker-cli`、`docker-cli-compose`、`curl`、`openssl`、`python3` 与 `coreutils`，以 root 运行以访问 Docker socket 并让 `setup.sh` 调整 MAS 数据目录属主。它需要在能访问 Docker 守护进程的主机上构建。

MAS 的上游提供者参数：

| 参数 | 值 |
|---|---|
| 发现文档 | `https://<域名>/.well-known/openid-configuration` |
| 授权类型 | `authorization_code`、`refresh_token` |
| 请求范围 | `openid profile email offline_access` |
| PKCE | 必须，`S256` |
| 后通道登出 | 使用上面填写的回调地址 |

## 启用归档

在 `atrium.env` 中填写：

```
ATRIUM_MATRIX_ARCHIVER_MXID=@archiver:matrix.example.com
ATRIUM_ARCHIVER_USER_ID=@archiver:matrix.example.com
ATRIUM_ARCHIVER_ACCESS_TOKEN=…
```

然后执行 `./up.sh archive`。检索接口在 `127.0.0.1:8082/archive/search`，凭据为 `atrium.env` 中的 `ATRIUM_ARCHIVER_API_TOKEN`。

## 生产 TLS

`init.sh` 会生成自签名证书，浏览器会提示不受信任。生产环境把证书覆盖到：

```
deploy/secrets/tls/tls.crt
deploy/secrets/tls/tls.key
```

域名在首次生成配置时通过 `ATRIUM_DOMAIN` 指定，例如 `ATRIUM_DOMAIN=id.example.com ./up.sh`。证书更新后执行 `docker compose --env-file atrium.env -f compose.yaml`（PostgreSQL 部署追加 `-f compose.postgres.yaml`）`restart identityd`。

## 管理控制台

部署完成后浏览器打开 `${ATRIUM_ISSUER}/console/`，使用 `bootstrap.json` 中的 `tenant_slug` 与 `admin_username`、`admin_password` 登录。控制台提供用户与组织单元管理、角色分配、多因素与端到端加密策略、OIDC 客户端、空间创建、会话撤销与审计日志校验；管理员创建的用户与客户端密钥只在响应中显示一次。

控制台与账号服务器共用会话；租户策略要求多因素认证时，未完成多因素校验的会话只能查看控制台，变更操作会引导至自助服务完成绑定后重新登录。

## 常用操作

下列 compose 命令默认包含 `-f compose.postgres.yaml`；libSQL 部署应去掉该参数。

```bash
# 查看状态与日志
docker compose --env-file atrium.env -f compose.yaml -f compose.postgres.yaml ps
docker compose --env-file atrium.env -f compose.yaml -f compose.postgres.yaml logs -f identityd

# 备份（数据库、密钥、归档状态；libSQL 本地文件会短暂停止写入服务）
./backup.sh

# 升级与回滚（会校验快照并在停止服务后执行安全结构对账；远程 Turso 需在 Turso 侧备份）
./upgrade.sh snapshot
./upgrade.sh apply --yes
./upgrade.sh rollback backups/upgrade-<时间戳>

# 手工等价命令
./backup.sh
docker compose --env-file atrium.env -f compose.yaml -f compose.postgres.yaml build identityd syncsd
docker compose --env-file atrium.env -f compose.yaml -f compose.postgres.yaml run --rm --no-deps identityd /usr/local/bin/identityd schema plan
docker compose --env-file atrium.env -f compose.yaml -f compose.postgres.yaml run --rm --no-deps identityd /usr/local/bin/identityd schema apply
docker compose --env-file atrium.env -f compose.yaml -f compose.postgres.yaml up -d identityd syncsd
```

`upgrade.sh apply` 的升级前快照依赖 `backup.sh`：远程 `libsql://` 部署会在生成快照时得到明确错误并停止，此时应先按 Turso 流程完成快照，再手动构建并重启服务。构建镜像后，脚本先运行 `identityd schema plan`，再停止 `identityd` 与 `syncsd`，使用新镜像执行 `identityd schema apply`，成功后才启动新服务。对账计划要求人工操作或 `schema apply` 遇到破坏性差异时，服务保持停止，数据库不会执行破坏性修改；请按错误清单在维护窗口显式处理，或使用 `./upgrade.sh rollback <快照目录>` 恢复快照。

## 端口

| 组件 | 端口 | 暴露范围 |
|---|---|---|
| identityd | 8443 | 对外，TLS |
| syncsd | 8081 | 回环，供同机 Synapse 调用 |
| archiver | 8082 | 回环，供检索 |
| PostgreSQL | 5432 | 容器网络（仅 PostgreSQL 部署） |

## 分布式部署

多应用节点、外部数据库、密钥分发、负载均衡与单活动同步实例的说明见 `distributed.md`。
