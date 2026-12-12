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

## 启动

```bash
cd deploy/matrix
./setup.sh
```

脚本会：

1. 校验回调 ULID 与 `atrium.env`、`bootstrap.json` 中的客户端密钥。
2. 生成 Matrix 数据库口令与 MAS/Synapse 共享密钥。
3. 用官方镜像生成 MAS 默认配置，再写入 OIDC 上游、Synapse 管理 API、PostgreSQL 与公开地址；监听沿用镜像默认的 web/internal 监听器。
4. 执行 MAS 数据库迁移。
5. 用官方镜像生成 Synapse 配置，并写入 `matrix_authentication_service` 与 appservice 注册。
6. 渲染 appservice 注册文件、Caddy 路由与 TLS。
7. 启动 `matrix-postgres`、`mas`、`synapse`、`matrix-proxy`。

访问：

- MAS：`https://<matrix 域名>/`
- Synapse：`https://<matrix 域名>/_matrix/client/versions`
- OIDC 上游：`https://<站点域名>/.well-known/openid-configuration`

## 生产要求

- 证书必须由 MAS 信任的 CA 签发；自签名证书必须把 CA 证书挂载进 MAS，并设置 `SSL_CERT_FILE`。`ATRIUM_MAS_DISCOVERY_MODE=insecure` 仅用于隔离测试。
- 反向代理只暴露 443，未暴露联邦 8448；需要联邦时另行配置。
- MAS 与 Synapse 容器应以固定非 root 用户运行，并收紧数据目录访问权限。
- 数据库备份、升级与回滚由部署方负责。
- MAS 上游账号导入、Matrix 客户端登录与后通道登出应在目标网络完成验收。

## 运维

```bash
docker compose --env-file matrix.env -f compose.yaml logs -f mas
docker compose --env-file matrix.env -f compose.yaml restart mas
```

MAS 配置同步在启动时执行；删除上游提供者需 `mas config sync --prune`。配置与密钥位于 `data/`，不得提交版本库。
