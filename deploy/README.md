# 部署

## 容器首次安装

不需要预先准备 `atrium.env`：

```bash
cd deploy
./first-run.sh
```

脚本生成 `deploy/.env` 中的数据库口令与安装令牌，启动 PostgreSQL 与账号服务器，并打印带令牌的安装地址。数据库连接串会在安装页预填。安装页写入命名卷 `atrium-data`，完成后账号服务器转入 8443。远程服务器必须使用日志中的一次性令牌，安装完成后安装端口在数分钟内关闭。

远程安装界面不再接受明文令牌。`first-run.sh` 会在 `deploy/secrets/setup/` 生成仅用于首次安装的自签名证书与私钥，并通过 `.env` 中的 `ATRIUM_SETUP_TLS_CERT_FILE`/`ATRIUM_SETUP_TLS_KEY_FILE` 挂载给容器，因此默认容器首装直接使用 `https://<地址>:8090/?token=…`，浏览器会提示自签名证书。安装完成后该端口关闭，站点证书仍由安装向导生成。

需要更换证书或由反向代理终止 TLS 时，可在 `.env` 中改用自定义证书路径，或设置 `ATRIUM_SETUP_TLS_REVERSE_PROXY=true` 显式确认代理存在。已有任一证书配置时脚本不会覆盖；未配置证书且未确认代理时，远程模式拒绝启动并输出错误。

`compose.yaml` 使用了 `env_file.required: false`，需要 Docker Compose 2.24 及以上。首次安装与显式配置不能同时使用同一个数据卷；已有 `atrium.env` 时使用 `./up.sh`。

首次安装选择 Matrix 或归档后，再启动对应 profile；`syncsd` 与 `archiver` 会等待命名卷中的初始化标记：

```bash
docker compose --env-file .env -f compose.yaml -f compose.postgres.yaml --profile matrix up -d
docker compose --env-file .env -f compose.yaml -f compose.postgres.yaml --profile matrix --profile archive up -d
```

## 显式配置部署

Linux 原生服务：见 `deploy/linux.md`，使用 systemd 单元，不需要 Docker。

Windows 服务器：见 `deploy/windows.md`，使用原生服务，不需要 Docker 与 bash。

Linux 容器部署的图形界面：`./gui.sh` 在浏览器中完成环境检查、选项填写、执行与结果查看，与命令行流程等价。

```bash
cd deploy
./gui.sh
```

界面默认只监听 `127.0.0.1:8090`，启动后自动打开浏览器。使用 `./bin/atrium-install --expose --token <令牌> --tls-cert <证书> --tls-key <私钥>` 可显式开启远程安装；也可以用 `--tls-reverse-proxy` 确认由反向代理终止 TLS。首次运行若没有 `bin/atrium-install`，需要本机具备 Go 工具链；也可以先执行 `make build-installer`，或把构建好的二进制放到 `bin/`。安装选项覆盖部署方式、站点域名、自签名或上传证书、管理员，以及 Matrix 与归档参数；执行阶段实时显示脚本输出，完成后显示控制台地址、租户标识、管理员账号与初始口令，并提供 `bootstrap.json` 下载。检测到现有 `atrium.env` 时沿用数据库口令与签名密钥，只更新站点与集成参数。自签名证书在站点域名变化时自动重新生成；上传证书会覆盖现有证书。

命令行方式一条命令完成：生成密钥与最小配置、启动数据库、执行迁移、创建租户与管理员、启动服务。Matrix 融合层参考编排见 `deploy/matrix/README.md`。

```bash
cd deploy
./up.sh
cat bootstrap.json
```

`bootstrap.json` 权限为 0600，包含管理员初始口令与客户端密钥，只在创建时出现一次，请立即转存到密码管理器。

## 三种模式

| 命令 | 启动内容 | 额外需要 |
|---|---|---|
| `./up.sh` | PostgreSQL 与账号服务器 | 无 |
| `./up.sh matrix` | 增加同步服务 | Matrix 令牌与 MAS 回调地址 |
| `./up.sh archive` | 增加同步服务与归档参与者 | 归档账号令牌 |

`up.sh` 只读取 `deploy/atrium.env`。文件不存在时自动生成，之后可以手工修改再重新执行。

## 启用 Matrix

在 `atrium.env` 中填写：

```
ATRIUM_MATRIX_AS_TOKEN=…
ATRIUM_MATRIX_HS_TOKEN=…
ATRIUM_MATRIX_REDIRECT_URI=https://matrix.example.com/oidc/callback
# 可选
ATRIUM_MATRIX_BACKCHANNEL_URI=https://matrix.example.com/oidc/backchannel-logout
ATRIUM_MATRIX_ADMIN_TOKEN=…
```

然后执行 `./up.sh matrix`。同步服务会在 127.0.0.1:8081 提供应用服务回调，把 `deploy/matrix/appservice.yaml` 注册到同机的 Synapse 即可。

图形化部署在填写两个服务令牌后会生成 `deploy/matrix/appservice.rendered.yaml`，其中占位符已替换为真实令牌，服务器名称也已按填写值渲染，可直接注册到 Synapse。数据库默认使用简单模式：填写地址、端口、管理员账号与口令后自动创建 `atrium` 数据库；需要自定义连接参数时切换到高级模式。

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

域名在首次生成配置时通过 `ATRIUM_DOMAIN` 指定，例如 `ATRIUM_DOMAIN=id.example.com ./up.sh`。证书更新后执行 `docker compose --env-file atrium.env -f compose.yaml -f compose.postgres.yaml restart identityd`。

## 管理控制台

部署完成后浏览器打开 `${ATRIUM_ISSUER}/console/`，使用 `bootstrap.json` 中的 `tenant_slug` 与 `admin_username`、`admin_password` 登录。控制台提供用户与组织单元管理、角色分配、多因素与端到端加密策略、OIDC 客户端、空间创建、会话撤销与审计日志校验；管理员创建的用户与客户端密钥只在响应中显示一次。

控制台与账号服务器共用会话；租户策略要求多因素认证时，未完成多因素校验的会话只能查看控制台，变更操作会引导至自助服务完成绑定后重新登录。

## 常用操作

```bash
# 查看状态与日志
docker compose --env-file atrium.env -f compose.yaml -f compose.postgres.yaml ps
docker compose --env-file atrium.env -f compose.yaml -f compose.postgres.yaml logs -f identityd

# 备份（数据库、密钥、归档状态）
./backup.sh

# 升级与回滚（会校验快照、检查迁移状态并保留升级前数据库）
./upgrade.sh status
./upgrade.sh apply --yes
./upgrade.sh rollback backups/upgrade-<时间戳>

# 手工等价命令
./backup.sh
docker compose --env-file atrium.env -f compose.yaml -f compose.postgres.yaml run --rm identityd /usr/local/bin/identityd migrate status --require-current
docker compose --env-file atrium.env -f compose.yaml -f compose.postgres.yaml up -d --build
```

## 端口

| 组件 | 端口 | 暴露范围 |
|---|---|---|
| identityd | 8443 | 对外，TLS |
| syncsd | 8081 | 回环，供同机 Synapse 调用 |
| archiver | 8082 | 回环，供检索 |
| PostgreSQL | 5432 | 容器网络 |

## 分布式部署

多应用节点、外部数据库、密钥分发、负载均衡与单活动同步实例的说明见 `distributed.md`。
