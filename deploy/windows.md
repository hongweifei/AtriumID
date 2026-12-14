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

向导填写站点域名、PostgreSQL 连接（简单模式自动创建数据库，高级模式使用完整连接串）、证书（自签名、PEM 或 PFX）、管理员与 Matrix 参数。完成后同一进程转入账号服务器，安装端口关闭，显示控制台地址与一次性凭据。域名使用 localhost 时控制台地址为 `https://localhost:8443/console/`。

## 安装后调整

管理控制台左侧“安装配置”可在线调整：

- 站点域名与 HTTPS 证书（自签名重新签发或上传 PEM；Windows 支持 PFX 首次安装，控制台使用 PEM）。
- Matrix 消息服务地址、两个服务令牌、管理员令牌、OIDC 回调与后通道登出。
- 归档账号、用户标识、访问令牌与检索令牌。
- 审计保留期与邮件告警：SMTP 主机、端口、加密方式、认证、发件人与收件人；留空关闭邮件，日志仍记录安全信号。

保存后写入环境文件并自动重启账号服务器；Linux 的同步与归档服务通过 `sync.reload`、`archive.reload` 路径单元重启，Windows 由账号服务器直接重启对应服务。当前管理控制台会话保存在数据库，重启后继续可用。

数据库连接、监听端口、数据目录与部署方式不支持在线修改，需要重新执行首次安装或修改环境文件后重启。

## PostgreSQL 连接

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

## 服务与配置

```powershell
sc.exe query atrium-identityd
sc.exe stop atrium-identityd
sc.exe start atrium-identityd
```

- 配置：数据目录下的 `atrium.env`，首次安装成功后写入。
- 日志：数据目录下的 `logs\identityd.log`、`syncsd.log`。
- 升级：替换可执行文件并重启服务。
- 重新安装：停止服务，删除 `atrium.env`，重启服务进入安装向导。
- 备份：`backup-native.ps1 -DataDir <数据目录>`；恢复：`restore-native.ps1 -Backup <目录> -DataDir <数据目录>`。
- 卸载：`uninstall-service.ps1 -DataDir <数据目录>`，默认保留数据；`-Purge` 一并删除。
- 日志超过 20 MiB 自动轮转为 `.log.1`；安装配置页提供配置回滚。

## Matrix 与归档

- Synapse 与 MAS 部署在 Linux 侧；安装向导生成的 `matrix\appservice.rendered.yaml` 注册到 Synapse。
- Windows 原生安装不包含归档参与者，归档随 Synapse 部署在 Linux。
- 首次安装只能在服务器本机访问；远程操作使用 RDP。
