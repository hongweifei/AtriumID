# 分布式部署

应用服务不持有跨请求内存状态：会话、令牌、变更游标、审计头、消费进度与安全检测状态都在中心数据库（PostgreSQL 或远程 libSQL/Turso）。把 `compose.yaml` 部署到多个节点，让 `ATRIUM_DATABASE_URL` 指向同一个受管 PostgreSQL 或远程 Turso/libSQL，即可分担认证负载；本地 libSQL 文件仅用于单节点部署。

## 步骤

1. 准备受管 PostgreSQL（或自建主备）或远程 Turso/libSQL，为每个节点设置相同的 `ATRIUM_DATABASE_URL` 与归档对应连接；远程 libSQL 需同时设置 `ATRIUM_DATABASE_AUTH_TOKEN` 与 `ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN`。PostgreSQL 连接池上限按节点数求和，不超过数据库上限。
2. 每个节点加载同一份 `secrets/oidc-keys`、`ATRIUM_FIELD_KEY` 与 `ATRIUM_ADMIN_TOKEN_SHA256`。签发密钥或字段密钥不一致会导致跨节点验签失败、多因素材料不可解密。
3. 准备共享数据库后启动节点，服务会自动对最新结构执行对账：空数据库初始化，已有数据库按实际状态补齐安全增量，并发启动由数据库锁串行化；破坏性差异会快速失败并给出人工操作清单，需按清单在维护窗口显式处理。
4. 负载均衡器终结 TLS，`ATRIUM_TRUSTED_PROXIES` 填其网段，否则来源地址与地理信息头不可信。
5. 只让一个 `syncsd` 处于服务状态；备用实例可以同时运行，重复消费依靠事件幂等键收敛，但会放大矩阵侧调用。
6. 所有节点启用 NTP 并监控偏移，指标按 `instance` 标签抓取。

单节点初始化仍可使用 `init.sh` 生成密钥与基础配置，再按上述规则调整数据库地址与密钥分发。

## 与单机的差异

| 项目 | 单机 | 分布式 |
|---|---|---|
| 数据库 | 同机 PostgreSQL 或本地 libSQL 文件 | 外部受管 PostgreSQL 或远程 Turso/libSQL |
| 备份 | `backup.sh` 一次完成；远程 Turso 由 Turso 托管 | 数据库由外部负责，节点备份 `secrets/` 与 `data/archiver/` |
| TLS | 应用节点直接终结 | 负载均衡器终结 |
| 升级 | 停机后重建容器 | 逐节点替换二进制与镜像；启动时自动执行安全结构对账，破坏性差异按人工清单处理 |
| 告警 | 抓取本机指标 | 按节点聚合去重 |

## 约束

- 数据库是共享状态的核心，其可用性决定整体可用性。
- 归档参与者每租户一个实例，分布式下同样按租户拆分，不共享本地状态存储。
- 多节点共享同一个审计链，写入由数据库行锁（PostgreSQL）或写事务与租约（libSQL）串行化，不需要额外协调；本地 libSQL 文件不具备跨节点共享能力。
