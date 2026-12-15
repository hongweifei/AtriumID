# Windows 服务器部署

Windows 使用原生服务；首次启动由账号服务器本身提供安装向导，不需要独立安装程序。

## 组成

| 组件 | 运行方式 | 说明 |
|---|---|---|
| `identityd.exe` | 服务 `atrium-identityd` | 账号服务器；首次启动提供安装向导 |
| `syncsd.exe` | 服务 `atrium-syncsd` | 选择 Matrix 后由安装向导启动 |
| `archiver.exe` | 服务 `atrium-archiver` | Linux 侧归档；Windows 安装包不包含 |

## 构建

在仓库根目录执行：

```powershell
.\build-windows.ps1
```

脚本构建 `identityd.exe` 与 `syncsd.exe`，复制服务脚本与 `matrix/appservice.yaml`，并输出到 `dist/atrium-windows-amd64/`。附加 `-Zip` 会生成 `dist/atrium-windows-amd64.zip`。

## 注册服务

把整个目录复制到服务器，以管理员身份打开 PowerShell：

```powershell
.\install-service.ps1
```

脚本只做系统级准备：

- 安装程序到 `C:\Program Files\Atrium`。
- 数据目录默认为程序目录下的 `data`，限制为 `SYSTEM` 与本机管理员访问；可用 `-DataDir` 指定绝对路径或相对安装目录的路径：
  ```powershell
  .\install-service.ps1 -DataDir D:\AtriumData
  ```
- 创建 `atrium-identityd` 自动启动服务，`atrium-syncsd`、`atrium-archiver` 按需启动服务。
- 创建防火墙入站规则 `Atrium-HTTPS`（TCP 8443）。
- 启动账号服务器。

此时配置文件不存在，账号服务器进入安装模式。

## 首次安装

在服务器本机打开：

```
http://127.0.0.1:8090/
```

向导填写站点域名、数据库连接（PostgreSQL 简单模式自动创建数据库、高级模式使用完整连接串；也可填写 `libsql://` 远程地址与访问令牌，或本地 `file:`/绝对路径文件）、证书（自签名、PEM 或 PFX）、管理员与 Matrix 参数。完成后同一进程转入账号服务器，安装端口关闭，显示控制台地址与一次性凭据。域名使用 localhost 时控制台地址为 `https://localhost:8443/console/`。

## 安装后调整

管理控制台左侧“安装配置”可在线调整：

- 站点域名与 HTTPS 证书（自签名重新签发或上传 PEM；Windows 支持 PFX 首次安装，控制台使用 PEM）。
- Matrix 消息服务地址、两个服务令牌、管理员令牌、OIDC 回调与后通道登出。
- 归档账号、用户标识、访问令牌与检索令牌。
- 审计保留期与邮件告警：SMTP 主机、端口、加密方式、认证、发件人与收件人；留空关闭邮件，日志仍记录安全信号。

上述运行时设置保存在数据库 `app_setting` 中，由管理控制台“应用配置”维护。数据目录中的 `atrium.env` 只保存引导、秘密、安装、部署拓扑、Matrix 部署集成与归档进程所需值；首次启动会把目录中缺失且旧环境仍提供的设置补种一次，之后数据库设置优先。Matrix 与 SMTP 的镜像值会同步写入环境文件，供 `deploy/matrix`、MAS 与 Compose 读取，账号服务器与同步服务运行时以数据库为准。

保存后写入数据库并生效；Linux 的同步与归档服务通过 `sync.reload`、`archive.reload` 路径单元重载，Windows 由账号服务器直接触发对应服务重载。当前管理控制台会话保存在数据库，重启后继续可用。

数据库连接、监听端口、数据目录与部署方式不支持在线修改，需要重新执行首次安装或修改环境文件后重启。

## 数据库连接

`atrium.env` 中的 `ATRIUM_DATABASE_URL` 决定数据库后端；归档参与者使用等价的 `ATRIUM_ARCHIVER_DATABASE_URL` 与 `ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN`。

### PostgreSQL

默认使用简单模式，只需要填写：

- 地址，通常为 `127.0.0.1`
- 端口，通常为 `5432`
- 管理员账号，通常为 `postgres`
- 管理员口令

安装程序自动创建名为 `atrium` 的数据库，连接参数由程序生成，不需要填写数据库名或 `sslmode`。账号需要具备创建数据库的权限；使用 `postgres` 超级用户可以直接完成。

需要指定已有数据库、外部连接参数或 SSL 时，勾选“高级数据库配置”，填写完整连接串：

```text
postgres://atrium:口令@127.0.0.1:5432/atrium?sslmode=disable
```

高级模式不会自动创建数据库。

如果 PostgreSQL 返回的中文错误文本出现乱码，说明服务器按照系统区域发送了非 UTF-8 文本。在 PostgreSQL 数据目录的 `postgresql.conf` 中设置：

```text
lc_messages = 'C'
```

重启 PostgreSQL 服务后错误文本使用 ASCII，客户端可以正常显示。

### 远程 Turso/libSQL

在安装向导或 `atrium.env` 中填写：

```text
ATRIUM_DATABASE_URL=libsql://atrium-example.turso.io
ATRIUM_DATABASE_AUTH_TOKEN=<访问令牌>
```

远程地址必须同时提供访问令牌且不能携带查询参数。安装程序只检查连通性与版本，不会尝试创建数据库；归档启用时，`ATRIUM_ARCHIVER_DATABASE_URL` 与 `ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN` 写入相同值。

### 本地 libSQL 文件

使用 `file:` 地址或绝对文件路径，例如：

```text
ATRIUM_DATABASE_URL=file:C:/ProgramData/Atrium/atrium.db
```

服务账号需要对数据库文件及父目录具有读写权限；安装程序会创建缺失的父目录与文件。本地 libSQL 为单写者模型，事务开始即获取写锁，长事务会阻塞其他写入，适合单节点小规模部署；多节点共享状态应选择 PostgreSQL 或远程 Turso/libSQL。

数据库结构以 `schema/postgres.sql` 与 `schema/libsql.sql` 的最新结构为唯一事实来源。服务启动时自动执行结构对账：空数据库应用完整结构；已有数据库按实际状态自动补齐安全增量并保留数据；删除列或表、类型与约束变更等破坏性差异会快速失败并给出具体人工操作清单，不提供破坏性自动执行开关。运维可使用 `identityd schema plan` 只读诊断，或使用 `identityd schema apply` 仅执行安全增量；备份与恢复仍按后端的独立流程执行。

## 服务与配置

```powershell
sc.exe query atrium-identityd
sc.exe stop atrium-identityd
sc.exe start atrium-identityd
```

- 配置：数据目录下的 `atrium.env`，首次安装成功后写入。
- 日志：数据目录下的 `logs\identityd.log`、`syncsd.log`。
- 升级：替换可执行文件并重启服务；启动时自动执行结构对账，安全增量自动应用，破坏性差异会返回错误与人工操作清单。升级前先运行 `backup-native.ps1`，对账失败时按清单处理并使用备份恢复。
- 重新安装：停止服务，删除 `atrium.env`，重启服务进入安装向导。
- 备份：`backup-native.ps1 -DataDir <数据目录>`；恢复：`restore-native.ps1 -Backup <目录> -DataDir <数据目录>`。PostgreSQL 产物为 `database.sql`；本地 libSQL 在存在 `sqlite3` 时使用 `.backup` 生成 `database.db.gz`，否则停止服务后生成 `database.db.tar.gz`；远程 `libsql://` 由 Turso 托管备份与恢复，脚本会明确拒绝。
- 卸载：`uninstall-service.ps1 -DataDir <数据目录>`，默认保留数据；`-Purge` 一并删除。
- 日志超过 20 MiB 自动轮转为 `.log.1`；安装配置页提供配置回滚。

## Matrix 与归档

- Synapse 与 MAS 部署在 Linux 侧；安装向导生成的 `matrix\appservice.rendered.yaml` 注册到 Synapse。
- Windows 原生安装不包含归档参与者，归档随 Synapse 部署在 Linux。
- 首次安装只能在服务器本机访问；远程操作使用 RDP。
