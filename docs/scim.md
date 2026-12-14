# SCIM 2.0 租户预配

Atrium 为每个租户提供 SCIM 2.0 用户与用户组预配接口。SCIM 写入的是租户目录本身：口令、MFA、会话、角色与租户资料仍归账号服务器所有，不做硬删除，也不会返回任何凭证材料。若账号已关联平台身份，它与其他关联账号共用该身份的凭据主账号（口令、TOTP、WebAuthn、恢复码与锁定状态）；SCIM 创建时生成的口令或 `active=false` 只作用于租户账号状态，不会复制或覆盖共享凭据，停用/归档主账号会触发确定性迁移。

## 基础地址

```text
https://<issuer>/scim/v2/tenants/<tenant-slug>
```

所有端点都要求 `Authorization: Bearer <scim-token>`。SCIM 路由不接受浏览器会话或 Cookie；Bearer 令牌的租户必须与路径中的 `tenant-slug` 一致。租户状态不是 `active` 时返回 `403`，令牌未知或已撤销时返回 `401`。

## 令牌管理

租户管理员可以在自己的租户内创建、查看和撤销 SCIM 令牌；平台服务凭据可以跨租户操作。创建与撤销要求 `identity.user.modify`，列出元数据要求 `identity.user.read`。

```bash
# 创建：响应中的 token 只出现这一次，数据库只保存 SHA-256 摘要
curl -sS -X POST https://id.example.com/admin/v1/tenants/<tenant-id>/scim-tokens \
  -H "Authorization: Bearer $ATRIUM_ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"name":"HR 预配"}'

# 列出元数据（不含明文令牌与摘要）
curl -sS https://id.example.com/admin/v1/tenants/<tenant-id>/scim-tokens \
  -H "Authorization: Bearer $ATRIUM_ADMIN_TOKEN"

# 撤销
curl -sS -X DELETE https://id.example.com/admin/v1/tenants/<tenant-id>/scim-tokens/<token-id> \
  -H "Authorization: Bearer $ATRIUM_ADMIN_TOKEN"
```

创建与撤销都会写入审计链，记录租户、操作者与令牌标识，绝不记录令牌明文。停用或归档的租户不能创建新令牌，既有令牌也不能继续调用 SCIM。令牌在成功认证时更新 `last_used_at`（最多每分钟一次）；如怀疑泄露，应立即撤销并重新签发。

## 发现端点

| 端点 | 内容 |
| --- | --- |
| `GET /ServiceProviderConfig` | PATCH、过滤与认证方式；明确声明不支持 Bulk、排序、ETag 与改密 |
| `GET /ResourceTypes` | `User` 与 `Group` 资源类型 |
| `GET /Schemas` | 两个核心 schema 的最小属性描述 |

发现端点同样要求 Bearer 令牌。响应 `Content-Type` 为 `application/scim+json`。

## 用户映射

| SCIM 属性 | Atrium 字段 | 说明 |
| --- | --- | --- |
| `id` | `app_user.id` | 只读 |
| `userName` | `username` | 租户内唯一；冲突返回 `409` / `uniqueness` |
| `name.formatted` | `display_name` | 缺省回退到 `userName` |
| `emails[primary].value` | `email` | 租户内大小写不敏感唯一；创建时省略则使用 `<userName>@scim.invalid` |
| `active` | `status == 'active'` | `false` 映射为 `disabled` |
| `meta.resourceType` | 固定 `User` | |
| `meta.created` / `meta.lastModified` | `created_at` / `updated_at` | RFC 3339 |
| `meta.location` | 绝对地址 | 指向该用户资源 |

创建账号时生成 32 字节随机口令并只保存 Argon2id 哈希，接口不会返回明文或哈希。内建密码不可用于登录，直到通过 Atrium 的密码重置流程设置口令。`active=false` 创建为 `disabled` 账号。

`PUT /Users/{id}` 按 SCIM 替换语义更新上述可变字段；省略 `emails` 时保留既有邮箱，省略 `active` 时按 SCIM 默认视为 `true`。`PATCH /Users/{id}` 支持：

- `replace active`（布尔）
- `replace name.formatted`（字符串或 `name` 对象）
- `replace emails`（数组、单个对象或字符串）
- `replace userName`（字符串）
- 无 `path`、值为上述属性的对象

`active=false` 会停用账号，并通过既有生命周期函数撤销该用户的全部会话与刷新令牌；`active=true` 会清除锁定并重新启用。已归档账号不能再通过 SCIM 修改。修改邮箱会清空邮箱验证时间；已存在的平台目录行只按邮箱关联策略尝试受限的主邮箱同步，SCIM 不会创建或合并平台身份。

`DELETE /Users/{id}` 采用软删除：账号进入 `archived`，设置归档清理期限，撤销会话与刷新令牌，但保留账号与凭证历史供审计。归档账号再次删除是幂等的。

## 用户组映射

| SCIM 属性 | Atrium 字段 | 说明 |
| --- | --- | --- |
| `id` | `user_group.id` | 只读 |
| `displayName` | `user_group.name` | 必填；同名不强制唯一 |
| `members[].value` | 用户 `id` | 必须是同租户账号 |
| `members[].display` | 用户名或显示名 | 只读，由服务端填充 |
| `meta.*` | 组创建时间 | `lastModified` 在 `user_group` 无更新时间列，当前等于创建时间 |

`POST /Groups` 从 `displayName` 派生安全的 `user_group.key`；冲突时自动追加短随机后缀。`PUT /Groups/{id}` 替换 `displayName` 与成员集合（省略 `members` 表示空集合）；`PATCH /Groups/{id}` 支持 `displayName` 与：

- `add members` 添加成员
- `replace members` 替换成员集合
- `remove members`（值为成员数组）移除成员
- `remove members[value eq "<user-id>"]` 移除指定成员

`DELETE /Groups/{id}` 删除用户组；成员关系与以该组为 subject 的角色绑定按数据库外键级联删除。所有成员变更都会发布既有的 `iam.group.member.changed` 领域事件。

## 过滤与分页

`GET /Users` 支持：

```text
userName eq "alice"
emails.value eq "alice@example.com"
active eq true
active eq false
```

`GET /Groups` 支持：

```text
displayName eq "研发组"
```

字符串比较大小写不敏感，属性名大小写不敏感。只支持单个 `eq` 比较；`and`、`or`、其他运算符和未知属性返回 `400` / `invalidFilter`，不会被静默忽略。

分页参数为 `startIndex`（从 1 开始，默认 1）与 `count`（默认 100，最大 100，`0` 只返回汇总）。列表按 `id` 稳定排序，响应包含 `totalResults`、`startIndex`、`itemsPerPage` 与 `Resources`。

## 错误与审计

错误使用 SCIM 错误 schema：

```json
{
  "schemas": ["urn:ietf:params:scim:api:messages:2.0:Error"],
  "status": "409",
  "scimType": "uniqueness",
  "detail": "userName 或邮箱已存在"
}
```

SCIM 写入产生以下审计动作，actor 为 `scim:<token-id>`，并携带租户、来源 IP 与请求标识：

- `scim.user.created`、`scim.user.updated`、`scim.user.deleted`
- `scim.group.created`、`scim.group.updated`、`scim.group.deleted`

令牌管理产生 `scim.token.created` 与 `scim.token.revoked`。审计明细不包含令牌、口令或哈希。

## 限制

- 不支持 Bulk/Batch、排序、ETag、`If-Match`、改密与企业扩展 schema。
- 只实现核心 User/Group 属性；`externalId`、`groups`（User 侧）、`roles` 等未映射属性会被忽略。
- `PATCH` 只支持本文列出的路径；用户属性移除、复杂过滤与多值精确定位不开放。
- 用户删除为归档，不是硬删除；保留口令历史、审计与平台身份关联。
- `user_group` 没有更新时间列，组的 `meta.lastModified` 暂时等于创建时间。
- SCIM 修改邮箱会清除验证状态：`all` 下仅在目标邮箱未被其他目录行占用、且该目录行其他活跃成员邮箱一致时移动主邮箱；`verified` 下新邮箱未验证，不会自动归并；`manual` 不移动。SCIM 不创建、合并或重新关联平台身份。
- 反向同步（Atrium 控制台变更推送回 IdP）不在本接口范围内，应由外部 IdP 定期拉取或通过 SCIM 重新对齐。
