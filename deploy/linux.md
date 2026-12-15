# Linux 原生部署

Linux 使用 systemd 原生服务；首次启动由账号服务器本身提供安装向导，不需要独立的部署程序。

## 组成

| 组件 | 运行方式 | 说明 |
|---|---|---|
| `identityd` | `atrium-identityd.service` | 账号服务器、OIDC、管理控制台、自助服务；首次启动提供安装向导 |
| `syncsd` | `atrium-syncsd.service` + `.path` | 选择接入 Matrix 后自动启动，监听 `127.0.0.1:8081` |
| `archiver` | `atrium-archiver.service` + `.path` | 选择归档后自动启动，监听 `127.0.0.1:8082` |
| 数据库 | 本机 PostgreSQL、远程 Turso/libSQL 或本地 libSQL 文件 | PostgreSQL 12 及以上（默认） |

## 构建

```bash
make build-linux
```

输出 `dist/atrium-linux-amd64/`：`identityd`、`syncsd`、`archiver`、`matrix/appservice.yaml`、`install-service.sh`。

## 注册服务

把整个目录复制到服务器，执行：

```bash
sudo ./install-service.sh
```

脚本只做系统级准备：

- 创建系统组与系统用户 `atrium`。
- 安装程序到 `/opt/atrium`，数据目录 `/var/lib/atrium`，配置目录 `/etc/atrium`。
- 写入 `atrium-identityd.service`、`atrium-syncsd.service`、`atrium-archiver.service` 及对应 `.path` 单元。
- 启用账号服务器与两个路径单元，启动 `atrium-identityd.service`。
- 检测到活动的 `ufw` 或 `firewalld` 时放行 TCP 8443。

此时配置文件不存在，账号服务器进入安装模式。

## 首次安装

浏览器打开：

```
http://127.0.0.1:8090/
```

向导依次完成：

1. 环境检查：配置目录、数据目录、端口与安装状态。
2. 安装选项：站点域名、数据库连接（PostgreSQL 简单模式自动创建数据库、高级模式使用完整连接串；也可填写 `libsql://` 远程地址与访问令牌，或 `file:/var/lib/atrium/atrium.db` 本地路径）、证书（自签名或 PEM）、管理员、Matrix 与归档参数。
3. 执行：生成字段密钥、管理令牌、RSA 签名密钥与证书；服务启动时自动对最新结构执行数据库对账，并完成租户初始化。
4. 完成：同一进程转入账号服务器，关闭安装端口，提供控制台地址与一次性凭据。

选择 Matrix 后写入 `matrix.enabled`，`atrium-syncsd.path` 触发同步服务；选择归档后写入 `archive.enabled`，`atrium-archiver.path` 触发归档参与者。未选择的组件不会启动。

首次安装只能访问回环地址；远程服务器使用 SSH 隧道：

```bash
ssh -L 8090:127.0.0.1:8090 root@server
```

安装完成后控制台使用 `https://<域名>/console/`；站点域名为 `localhost` 时使用 `https://localhost:8443/console/`。

## 数据库选择

`/etc/atrium/atrium.env` 中的 `ATRIUM_DATABASE_URL` 决定后端，归档参与者使用等价的 `ATRIUM_ARCHIVER_DATABASE_URL` 与 `ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN`：

- PostgreSQL（默认）：`postgres://…` 或 `postgresql://…`。安装程序在目标库不存在时自动创建数据库；本地或外部 PostgreSQL 均可。
- 远程 Turso/libSQL：`libsql://<主机>`，必须同时设置 `ATRIUM_DATABASE_AUTH_TOKEN`（远程地址不得携带查询参数）。安装程序只检查连通性与版本，不尝试创建数据库。
- 本地 libSQL 文件：`file:/var/lib/atrium/atrium.db` 或 `/var/lib/atrium/atrium.db`。服务用户 `atrium` 必须能读写数据库文件及其父目录；推荐放在 `/var/lib/atrium` 下，与数据目录一并备份与转移。

本地 libSQL 为单写者模型，事务开始即获取写锁，长事务会阻塞其他写操作，应用层应保持事务短小。本地文件只适合单节点部署；多节点共享同一数据库时应选择 PostgreSQL 或远程 Turso/libSQL。

数据库结构以 `schema/postgres.sql` 与 `schema/libsql.sql` 的最新结构为唯一事实来源。服务启动时自动执行结构对账：空数据库应用完整结构；已有数据库按实际状态自动补齐安全增量并保留数据；删除列或表、类型与约束变更等破坏性差异会快速失败并给出具体人工操作清单，不提供破坏性自动执行开关。运维可使用 `identityd schema plan` 只读诊断，或使用 `identityd schema apply` 仅执行安全增量；备份与恢复仍按后端的独立流程执行。

## 安装后调整

管理控制台左侧“安装配置”可在线调整：

- 站点域名与 HTTPS 证书（自签名重新签发或上传 PEM；Windows 支持 PFX 首次安装，控制台使用 PEM）。
- Matrix 消息服务地址、两个服务令牌、管理员令牌、OIDC 回调与后通道登出。
- 归档账号、用户标识、访问令牌与检索令牌。
- 审计保留期与邮件告警：SMTP 主机、端口、加密方式、认证、发件人与收件人；留空关闭邮件，日志仍记录安全信号。

上述运行时设置保存在数据库 `app_setting` 中，由管理控制台“应用配置”维护。`/etc/atrium/atrium.env` 只保存引导、秘密、安装、部署拓扑、Matrix 部署集成与归档进程所需值；首次启动会把目录中缺失且旧环境仍提供的设置补种一次，之后数据库设置优先。Matrix 与 SMTP 的镜像值会同步写入环境文件，供 `deploy/matrix`、MAS 与 Compose 读取，账号服务器与同步服务运行时以数据库为准。

保存后写入数据库并生效；Linux 的同步与归档服务通过 `sync.reload`、`archive.reload` 路径单元重载，当前管理控制台会话保存在数据库，重启后继续可用。

数据库连接、监听端口、数据目录与部署方式不支持在线修改，需要重新执行首次安装或修改环境文件后重启。

## 服务与配置

```bash
systemctl status atrium-identityd.service
journalctl -u atrium-identityd.service -f
systemctl restart atrium-identityd.service
```

- 配置：`/etc/atrium/atrium.env`，首次安装成功后写入。
- 数据：`/var/lib/atrium`，包含证书、签名密钥、`bootstrap.json` 与归档数据。
- 归档进程：systemd 通过 `EnvironmentFile=/etc/atrium/atrium.env` 向 `atrium-archiver.service` 提供环境变量；`identityd` 与 `syncsd` 使用 `--env-file` 读取同一文件。Docker Compose 对归档容器使用 `env_file`。
- 升级：替换 `/opt/atrium` 下的可执行文件，重启对应服务；启动时自动执行结构对账，安全增量自动应用，破坏性差异会返回错误与人工操作清单。升级前先运行 `backup-native.sh`，对账失败时按清单处理并使用备份恢复。
- 重新安装：停止服务，删除 `/etc/atrium/atrium.env`（保留数据目录或一并清理），重启账号服务器进入安装向导。
- 备份：`./backup-native.sh`；恢复：`./restore-native.sh <备份目录> [--yes]`。PostgreSQL 产物为 `database.sql.gz`；本地 libSQL 在存在 `sqlite3` 时使用 `.backup` 生成 `database.db.gz`，否则停止服务后生成 `database.db.tar.gz`；远程 `libsql://` 由 Turso 托管备份与恢复，脚本会明确拒绝并返回非零。
- 卸载：`./uninstall-service.sh`，默认保留数据；`--purge` 一并删除。
- 日志轮转由 `/etc/logrotate.d/atrium` 管理。
- 安装配置页提供“回滚上一版配置”。

## Matrix 与归档

- Synapse 与 MAS 部署在本机或独立主机；账号服务器通过 OIDC 提供身份源。
- 安装向导生成 `/var/lib/atrium/matrix/appservice.rendered.yaml`，注册到 Synapse 并重启。
- 归档检索接口 `127.0.0.1:8082/archive/search`，凭据只在安装结果中显示一次。
- 启用归档时若此前只有核心模式，会轮换管理 API 令牌，仅影响仍在使用旧令牌的外部自动化。

## 容器部署

Docker Compose 仍使用显式配置文件：`deploy/up.sh` 与 `deploy/gui.sh`，见 `deploy/README.md`。
