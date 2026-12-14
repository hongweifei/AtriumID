# 平台身份（Platform Identity）

本文档定义 Atrium **平台级身份契约**：全局 `platform_identity`、租户账号成员关系、平台管理 API，以及 OIDC 中稳定的 `platform_id` 声明。它是开发者与集成方的契约来源；OpenAPI 见 [`openapi/platform-identity.yaml`](openapi/platform-identity.yaml)，TypeScript 客户端见 [`../sdk/typescript`](../sdk/typescript)。

> **契约状态**
>
> 本契约已与 `main` 上的 Go 实现和 PostgreSQL/HTTP 集成测试对齐（迁移 `0020_platform_identity.sql`、`0021_platform_enforcement.sql`、`0026_platform_credentials.sql` 与 `0027_platform_credential_repair.sql`、`/platform/v1`、令牌与 `/userinfo` 的 `platform_id`）。修改字段、状态码、合并语义或 claim 时必须同步本契约、OpenAPI、SDK 与集成测试，不能由客户端静默兼容两套行为。

## 1. 目标与边界

一个自然人在 Atrium 中可能拥有多个租户账号。平台身份解决“**这是同一个人**”和“这个人在哪些租户有账号”。同一平台身份下只有一个**凭据主账号**（credential owner）：所有关联租户账号共用该主账号的口令、多因素因子、恢复码与锁定状态；租户账号本身仍是会话、角色、权限与账号状态的边界。

```mermaid
erDiagram
  PLATFORM_IDENTITY ||--o{ IDENTITY_MEMBERSHIP : has
  PLATFORM_IDENTITY {
    uuid id PK
    string primary_email
    string display_name
    string status
    uuid merged_into
    uuid credential_user_id
    timestamptz created_at
    timestamptz updated_at
  }
  IDENTITY_MEMBERSHIP {
    uuid tenant_id PK
    uuid user_id PK
    uuid identity_id FK
    string link_source
    timestamptz linked_at
  }
  TENANT ||--o{ IDENTITY_MEMBERSHIP : owns
  APP_USER ||--o| IDENTITY_MEMBERSHIP : "tenant account"
```

- `platform_identity` 是**全局**记录，跨租户唯一。
- `identity_membership` 把全局身份指向某个租户的 `app_user`；唯一键是 `(tenant_id, user_id)`，一个租户账号最多绑定一个平台身份。
- 一个平台身份只有一个**凭据主账号**（`credential_user_id`），它是口令、密码历史、TOTP、WebAuthn、恢复码与登录失败/锁定状态的唯一来源。
- 租户账号仍是会话、角色、租户内权限与账号状态的权威来源；一次登录仍属于目标租户账号。

### 1.1 统一的内容

- 跨租户稳定的个人标识 `platform_id`。
- 全局目录状态（`active` / `suspended` / `merged`）。
- 人员与租户账号的成员关系视图。
- 按 `ATRIUM_PLATFORM_EMAIL_LINK_POLICY` 策略决定新账号是否按规范化邮箱自动加入已有目录行（`all` / `verified` / `manual`）；关联建立后按凭据主账号统一认证。
- 凭据主账号的选择与解除关联/停用后的确定性回退。
- 显式合并（merge）与合并后的墓碑（tombstone）关联。
- 平台目录层的 `primary_email`、`display_name`（用于检索与展示，不等同于租户账号资料）。

### 1.2 明确不统一的内容

| 能力 | 归属 |
| --- | --- |
| 口令、密码哈希、密码历史 | 平台身份的凭据主账号（所有关联账号共用） |
| TOTP、WebAuthn、恢复码、MFA 因子注册 | 平台身份的凭据主账号（所有关联账号共用） |
| 登录失败计数、锁定状态 | 平台身份的凭据主账号（阻止通过其他关联账号绕过） |
| MFA 策略要求 | 租户/角色策略（按目标租户与目标账号角色计算） |
| 登录会话、access/refresh token、refresh token family | 租户账号（一次登录属于目标租户账号） |
| 账号启停、归档 | 租户账号（`user_status`） |
| 角色、权限、组、组织单元 | 租户范围 |
| 用户名、租户内邮箱、locale | 租户账号 |
| 审计与登录历史 | 租户范围；平台合并操作另有平台审计 |
| OIDC 客户端、redirect URI、租户策略 | 租户/客户端配置 |

因此：

- 平台身份 `suspended` 不删除共享凭据、不注销 MFA，但会**撤销所有关联账号的登录会话与刷新令牌**、阻止新的令牌签发，并使已签发的访问令牌在 `/introspect`、`/userinfo` 上失效，并让会话认证与控制台返回 `403`；仍携带有效管理员令牌的请求也会被管理 API 以 `403` 拒绝。重新激活不会恢复已撤销的会话。
- 解除一条 membership 只删除目录关联，**不会**删除或停用租户账号；若解除的是凭据主账号，会自动改选下一个 active 关联账号，没有则清空。
- 合并身份会重指向 membership，并把凭据主账号收敛到目标身份下的 active 关联账号；两个租户账号仍不是同一个登录主体，会话与角色不合并。
- 停用/归档凭据主账号时，若存在其他 active 关联账号，凭据主账号会自动迁移到最早的 active 关联账号；不会留下“凭据指向已停用账号”的关联账号。

## 2. 数据模型

### 2.1 PlatformIdentity

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `id` | UUID | 全局平台身份 ID，也是 `platform_id` 声明的值。 |
| `primary_email` | string | 目录主邮箱，用于检索/展示。**不是唯一键**：`verified`/`manual` 策略下同一邮箱可暂时出现在多个目录行，需通过验证合并或人工合并收敛。 |
| `display_name` | string | 目录显示名。 |
| `status` | `active` \| `suspended` \| `merged` | `merged` 由 merge 产生，是终态墓碑。 |
| `created_at` | RFC 3339 | 创建时间。 |
| `updated_at` | RFC 3339 | 最后更新时间。 |
| `merged_into` | UUID \| null | 已合并时指向目标身份。 |
| `credential_user_id` | UUID \| null | 凭据主账号。口令、密码历史、TOTP、WebAuthn、恢复码与锁定状态以它为准；普通目录 API 不对外暴露该内部字段。 |

### 2.2 IdentityMembership

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `tenant_id` | UUID | 租户 ID。 |
| `tenant_slug` | string | 租户 slug。 |
| `tenant_name` | string | 租户名称。 |
| `user_id` | UUID | 租户内用户 ID；OIDC `sub` 仍是这个值。 |
| `username` | string | 租户内用户名。 |
| `email` | string | 租户账号邮箱。 |
| `user_status` | string | 租户账号状态（例如 `active`、`disabled`、`archived`），与平台状态独立。 |
| `link_source` | string \| null | 关联来源，例如 `email`（新建账号按邮箱）、`manual`（管理员显式建立）；客户端应按不透明字符串处理。 |
| `linked_at` | RFC 3339 | 关联建立时间。 |

字段名与 JSON 一致，均为 snake_case。ID 按不透明字符串处理，不要解析 UUID 版本或从 ID 推断租户。

### 2.3 凭据主账号

- 一个 `platform_identity` 最多记录一个 `credential_user_id`，它必须是**该身份下的 active 关联账号**；跨身份账号永远不能被设为主账号。
- 迁移 `0026_platform_credentials.sql` 为既有身份回填最早的 active 关联账号（按 `linked_at`、`user_id` 确定性排序）；`0027_platform_credential_repair.sql` 再把空 `password_hash` 的主账号修复为最早的、具有可用本地口令的 active 关联账号，没有则清空。
- 选择顺序优先“有可用本地口令的 active 关联账号”（同组内按 `linked_at`、`user_id` 最早），只有所有 active 关联账号都没有口令时才回退到无口令账号。无口令主账号仍可承载 TOTP/WebAuthn 等因子，但口令登录会明确失败，直到管理员设置口令。
- 新账号加入目录、显式关联或合并后，若主账号为空则选最早的 active 关联账号；已有健康主账号不会被覆盖。
- 解除关联或停用/归档当前主账号时，自动改选最早的 active 关联账号；没有则清空。重新激活某个关联账号后，登录解析会重新选择它，无需人工回填。
- 认证解析失败（没有任何 active 关联账号、或目录行不可用）时登录显式失败，绝不回退到某个租户账号中已失效的旧口令哈希。

## 3. 平台管理 API

### 3.1 认证与授权

- Base URL：身份服务部署源，例如 `https://identity.example.com`。
- 认证：`Authorization: Bearer <platform-admin-or-service-token>`。
- 权限：
  - 读取：`platform.identity.read`
  - 变更：`platform.identity.manage`
- 这些是**平台级**权限，不是租户管理员权限。租户管理会话或租户服务凭据不能调用本 API。
- 成功响应为 `application/json`；错误为 RFC 7807 `application/problem+json`。
- `platform_id`/`identityID` 是全局标识，不代表调用者获得任何租户内权限。

### 3.2 错误格式

```json
{
  "type": "https://identity.example.com/problems/membership-exists",
  "title": "Conflict",
  "status": 409,
  "detail": "The tenant account is already linked to this identity.",
  "code": "membership_exists",
  "instance": "/platform/v1/identities/11111111-1111-4111-8111-111111111111/memberships"
}
```

`type`、`title`、`status` 必有；`detail`、`code`、`instance` 可能省略。客户端应以 HTTP 状态码 + `code` 判断分支，不要把 `detail` 当稳定接口。

常见 `code`：`invalid_request`、`invalid_cursor`、`unauthorized`、`forbidden`、`not_found`、`conflict`、`membership_exists`、`invalid_state`、`rate_limited`、`internal_error`。

### 3.3 列出身份

```sh
curl -sS "$BASE/platform/v1/identities?query=alice&status=active&limit=50" \
  -H "Authorization: Bearer $ATRIUM_ADMIN_TOKEN"
```

```json
{
  "identities": [
    {
      "id": "11111111-1111-4111-8111-111111111111",
      "primary_email": "alice@example.com",
      "display_name": "Alice Chen",
      "status": "active",
      "created_at": "2026-01-05T09:30:00Z",
      "updated_at": "2026-01-12T15:04:11Z",
      "merged_into": null
    }
  ],
  "next_cursor": null
}
```

参数：

- `query`：可选，对 `primary_email`、`display_name` 做大小写不敏感的包含/前缀检索。
- `status`：可选，`active` / `suspended` / `merged`。
- `limit`：1..100，默认 50。
- `cursor`：上一页返回的 `next_cursor`，不透明。

### 3.4 读取单个身份

```sh
curl -sS "$BASE/platform/v1/identities/$IDENTITY_ID" \
  -H "Authorization: Bearer $ATRIUM_ADMIN_TOKEN"
```

已合并来源仍可读取：`status` 为 `merged`，`merged_into` 指向目标。消费者应先跟随 `merged_into` 再使用目标身份。

### 3.5 列出成员关系

```sh
curl -sS "$BASE/platform/v1/identities/$IDENTITY_ID/memberships" \
  -H "Authorization: Bearer $ATRIUM_ADMIN_TOKEN"
```

```json
{
  "memberships": [
    {
      "tenant_id": "22222222-2222-4222-8222-222222222222",
      "tenant_slug": "acme",
      "tenant_name": "Acme Corporation",
      "user_id": "33333333-3333-4333-8333-333333333333",
      "username": "alice",
      "email": "alice@acme.example",
      "user_status": "active",
      "link_source": "email",
      "linked_at": "2026-01-06T10:00:00Z"
    }
  ]
}
```

该集合不分页；一个人的租户数量有限。合并来源的成员关系已重指向目标，因此来源返回空集合，历史合并事实以审计记录为准。

### 3.6 新增成员关系

```sh
curl -sS -X POST "$BASE/platform/v1/identities/$IDENTITY_ID/memberships" \
  -H "Authorization: Bearer $ATRIUM_ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "tenant_id": "22222222-2222-4222-8222-222222222222",
    "user_id": "33333333-3333-4333-8333-333333333333",
    "link_source": "manual"
  }'
```

- 账号必须已存在于指定租户；否则 `404 not_found`。
- `link_source` 可省略；服务端可记录默认来源。新账号按邮箱自动关联使用 `email`。
- **新关联**返回 `201` 与创建的完整 membership。
- **同一身份重复关联同一账号**返回 `200` 与已存在的完整 membership；请求幂等，不产生重复行。
- 账号已关联到**另一个**平台身份时返回 `409 membership_exists`。需要先 `DELETE` 原关联，或按治理流程合并两个身份，不能静默改绑。

### 3.7 删除成员关系

```sh
curl -sS -i -X DELETE \
  "$BASE/platform/v1/identities/$IDENTITY_ID/memberships/$TENANT_ID/$USER_ID" \
  -H "Authorization: Bearer $ATRIUM_ADMIN_TOKEN"
# HTTP/1.1 204 No Content
```

只删除目录关联；租户账号、角色与会话不变。解除的若是凭据主账号，服务端会把主账号迁移到最早的 active 关联账号（没有则清空）。

### 3.8 暂停/恢复目录身份

```sh
curl -sS -X POST "$BASE/platform/v1/identities/$IDENTITY_ID/status" \
  -H "Authorization: Bearer $ATRIUM_ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"status":"suspended"}'
```

```json
{
  "id": "11111111-1111-4111-8111-111111111111",
  "primary_email": "alice@example.com",
  "display_name": "Alice Chen",
  "status": "suspended",
  "created_at": "2026-01-05T09:30:00Z",
  "updated_at": "2026-03-01T12:00:00Z",
  "merged_into": null
}
```

允许 `active`、`suspended`。切换为 `suspended` 时，服务端在**同一事务**内：

- 撤销所有关联租户账号的未撤销登录会话（`revoke_reason=platform_identity_suspended`）。
- 撤销这些账号的全部未撤销 refresh token（同一 family 一并失效）。
- 阻止新的令牌签发（授权码兑换与刷新授予均失败）。
- 让已签发的 access token 失效：`/introspect` 按 `tenant_id` + `sub` 解析当前目录状态，`/userinfo`、会话自助接口、控制台会话与管理面的用户主体同样拒绝缺失或非 `active` 的目录行。不依赖令牌中可能过期的 `platform_id` 声明。

不会做的事：

- 不删除共享凭据，不解除 MFA，不修改租户账号 `user_status`。
- 不枚举或改写已签发的 JWT；其失效是运行时解析目录状态的结果。
- 对已合并墓碑不能恢复为 `active`（`422 invalid_state`）。
- 重复设置同一状态是幂等的；撤销计数（账号、会话、刷新令牌）写入平台审计与管理 API 的领域事件，控制台会显示通知。

撤销是单向的：切回 `active` 只恢复“可以签发新令牌”，**不会**恢复已撤销的会话或 refresh token。用户需要重新登录。响应体仍只返回 `PlatformIdentity`；计数在审计/事件中查询。

### 3.9 合并身份

```sh
curl -sS -X POST "$BASE/platform/v1/identities/merge" \
  -H "Authorization: Bearer $ATRIUM_ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "source_id": "44444444-4444-4444-8444-444444444444",
    "target_id": "11111111-1111-4111-8111-111111111111"
  }'
```

- 成功返回 `200` 与目标身份。
- 来源标记为 `merged`，`merged_into = target_id`，作为墓碑保留，不能再次作为其他合并的来源。
- membership 重指向目标；完全相同的重复关联会折叠。
- 目标处于 `suspended` 时合并仍允许，目标状态保持。
- `source_id == target_id`、来源已合并到不同目标、目标本身已合并：`422 invalid_state`。
- 同一合并请求重放且来源已指向该目标：幂等返回目标。
- 并发状态变化：`409 conflict`。
- 本契约**没有取消合并接口**；合并前应确认并在审计中记录。

合并不会删除任何租户账号，也不会复制口令或 MFA 因子；它只重指向成员关系，并在目标身份缺失/失效主账号时收敛到最早的 active 关联账号。合并后所有关联账号仍共用该主账号的凭据。

## 4. OIDC 与 `platform_id`

### 4.1 发现与端点

沿用身份服务现有的 OIDC 发现文档：

```sh
curl -sS "$BASE/.well-known/openid-configuration"
```

契约要求：

- `authorization_endpoint`、`token_endpoint`、`userinfo_endpoint`、`jwks_uri` 可用。
- `code_challenge_methods_supported` 包含 `S256`。
- `claims_supported` 包含 `platform_id`（与 `sub`、`tenant_id`、`email`、`name` 等并列）。
- 授权码流程只支持 `response_type=code`；公共客户端使用 `token_endpoint_auth_method=none`。

### 4.2 授权码 + PKCE S256 流程

```mermaid
sequenceDiagram
  participant U as 用户浏览器
  participant App as 应用（公共客户端）
  participant ID as identityd
  participant DB as PostgreSQL

  App->>App: 生成 code_verifier（43-128 字符）、challenge=S256(verifier)、state、nonce
  App-->>U: 302 authorization_endpoint?response_type=code&client_id=...&redirect_uri=...&code_challenge=...&code_challenge_method=S256&state=...&nonce=...
  U->>ID: GET /authorize
  ID->>DB: 校验客户端、redirect URI、PKCE 参数
  ID-->>U: 登录 / MFA / 同意
  ID-->>App: 302 redirect_uri?code=...&state=...
  App->>App: 校验 state
  App->>ID: POST /token grant_type=authorization_code code code_verifier client_id redirect_uri
  ID->>DB: 消费授权码并校验 PKCE S256
  ID-->>App: access_token id_token refresh_token
  App->>ID: GET /userinfo Authorization: Bearer access_token
  ID-->>App: sub platform_id tenant_id email ...
```

要求：

- `code_verifier` 每次授权新生成，43–128 字符，字符集 `[A-Za-z0-9-._~]`；`code_challenge = BASE64URL(SHA256(verifier))`，`code_challenge_method=S256`。
- 校验 `state` 防 CSRF；校验 ID token 的 `nonce`、`iss`、`aud`、`exp` 与签名。
- 授权码一次性使用；刷新令牌轮换，重用触发令牌族撤销。
- 公共客户端（浏览器、桌面、移动）**不得**持有 client secret，token 请求中不发送 `client_secret`。
- access token 只通过 `Authorization: Bearer` 发送，不放入查询参数、URL 片段或日志。

TypeScript SDK：

```ts
import {
  buildAuthorizationUrl,
  createPkcePair,
  exchangeAuthorizationCode,
  fetchOidcDiscovery,
  fetchUserInfo,
} from "@atrium/platform-sdk";

const discovery = await fetchOidcDiscovery(fetch, "https://identity.example.com");
const pkce = await createPkcePair();
const state = crypto.randomUUID();
const nonce = crypto.randomUUID();

location.assign(buildAuthorizationUrl({
  authorizationEndpoint: discovery.authorization_endpoint,
  clientId: "atrium-web",
  redirectUri: `${location.origin}/callback`,
  codeChallenge: pkce.challenge,
  state,
  nonce,
}));

// 回调后先校验 state
const tokens = await exchangeAuthorizationCode({
  fetch,
  tokenEndpoint: discovery.token_endpoint,
  clientId: "atrium-web",
  code,
  codeVerifier: pkce.verifier,
  redirectUri: `${location.origin}/callback`,
});
const userInfo = await fetchUserInfo(fetch, discovery.userinfo_endpoint, tokens.access_token);
```

### 4.3 Claims

| Claim | 含义 |
| --- | --- |
| `sub` | **租户内用户 ID**。始终代表当前租户账号，不跨租户稳定。 |
| `platform_id` | 全局平台身份 ID，同一自然人在不同租户登录时相同。 |
| `tenant_id` | 当前登录所属租户。 |
| `email`、`email_verified` | 当前租户账号邮箱。 |
| `name`、`preferred_username` | 当前租户账号资料。 |
| `roles`、`groups`、`org_units`、`permissions` | 租户内授权视图，永远只在当前租户有效。 |

`platform_id` 是关联标识，不是授权凭据：

- 不能因为两个账号 `platform_id` 相同，就自动授予跨租户数据访问。
- 应用收到 `platform_id` 后仍以 `sub` + `tenant_id` 做租户内授权。
- 不要把邮箱当作应用侧身份主键；邮箱可变、可重复。应用跨租户关联应使用服务端返回的 `platform_id`，而不是自行按邮箱匹配。目录的邮箱自动关联是服务端治理行为，可能被人工纠正。

旧 token 可能没有 `platform_id`。应用应刷新 token 或重新认证后再做跨租户关联；不要用邮箱回退猜测。服务端校验不依赖该声明：自省与会话接口按 `tenant_id` + `sub` 解析当前目录行，因此目录暂停后旧访问令牌同样失效。

### 4.4 租户选择与关联账号会话复用

**租户/客户端选择仍由应用完成**：应用决定本次要登录哪个租户，并选择该租户绑定的 `client_id`、redirect URI 与策略。平台身份不是选择租户的输入，也不能把一个租户的 access token 用于另一个租户。

在同一个人已经通过平台身份关联多个租户账号的前提下，服务端提供两类**会话复用**：

1. **控制台账号切换**（`/console/accounts`）
   - 已登录任一租户账号的用户可看到同一 `platform_id` 下状态为 active 的关联账号。
   - 切换会撤销当前租户会话及其 refresh token，并为目标租户账号建立新会话；不会复制、修改或重新绑定共享口令/MFA 因子，也不改变目标账号的角色。
   - 若目标租户的 MFA 策略无法由当前会话的 `amr` 满足，切换被拒绝，用户必须退出后使用目标租户账号正常登录并完成验证。
   - 所有切换要求控制台 CSRF 校验，并写入 `session.tenant_switched` 审计。
2. **OIDC 链接感知 SSO**
   - 浏览器已有租户 A 的会话，而本次授权请求属于租户 B 的客户端时，服务端可复用该已认证会话，为目标租户 B 中已关联的 active 账号建立会话并替换浏览器 session cookie，然后继续原来的授权请求。
   - 仅当以下条件全部成立时才复用：会话未过期且满足 `max_age`、`prompt` 不是 `login`、平台身份为 `active`、B 侧存在 active 且已关联的账号、B 的 MFA 策略可由当前会话的 `amr`/`acr` 满足。
   - 任一条不成立（包括无关联、目标账号 disabled/archived、目标租户停用、平台身份 suspended、MFA 不满足）都会回退到租户 B 的正常登录流程，而不是静默切换。
   - 切换会撤销原租户 A 的会话与 refresh token，并写入 `session.tenant_sso` 审计；浏览器随后只持有 B 的会话 cookie。
   - 目标租户账号的 `sub` 改变、`tenant_id` 改变，`platform_id` 不变。应用仍必须按 `sub` + `tenant_id` 做租户内授权。

**边界**：关联账号共享“同一自然人”、同一套口令/MFA 因子/恢复码/锁定状态，以及已认证会话复用。租户角色、权限、账号状态、会话与审计仍分别属于各租户账号；凭据不会为每个账号复制一份。若 B 要求 MFA 而当前会话没有满足，用户必须在 B 完成验证（使用共享因子）。控制台切换与 OIDC SSO 都不是跨租户数据访问授权。

### 4.5 共享凭据的登录与自助服务

- 口令登录先解析目标租户账号，再解析其平台身份与凭据主账号。口令校验、密码过期、密码历史、失败计数/锁定、TOTP、WebAuthn、恢复码与强制 MFA 绑定全部作用于主账号；创建的会话仍属于目标租户账号，`sub`、角色与权限不变。
- 目标账号 disabled/archived 时拒绝登录。主账号被停用或解除关联时，服务端先尝试其他 active 关联账号；没有可用主账号则明确失败，不回退到旧哈希。
- 失败登录与锁定记录写在主账号上，因此无法通过同身份的其他关联账号绕过锁定。
- 自助修改密码、通过重置链接设置密码、管理 TOTP/WebAuthn/恢复码都更新主账号。修改密码与重置会撤销所有关联账号的旧会话与刷新令牌（自助修改保留当前会话）；自助服务页会提示该凭据同时作用于所有关联账号。
- 审计 actor 仍是本次登录/操作的目标账号，detail 额外记录 `credential_user_id`。
- 管理端停用/归档主账号会自动迁移主账号；普通账号停用不会影响共享凭据。

## 5. 分页

- `limit`：整数 1..100，默认 50；越界返回 `400 invalid_request`。
- `cursor`：不透明字符串；客户端不得解析、拼接、长期持久化或跨查询复用。
- 响应 `next_cursor` 为 `null` 表示结束；为空数组但游标非空时仍应继续。
- 非法/过期游标返回 `400 invalid_cursor`，客户端应从头重新遍历。
- 排序在一次游标遍历内稳定；不同遍历之间可能因新增/合并而变化。需要完整快照时应记录遍历时间并处理重复项。

## 6. 安全与租户管理员隔离

- 平台管理 token 只允许在服务端使用；不得下发浏览器、移动端、桌面端，不得写入 URL、日志、监控标签或错误信息。建议独立服务账号、最小权限、定期轮换，并按环境隔离。
- `platform.identity.read` 会暴露跨租户的账号、邮箱与租户归属，属于高敏感权限；`platform.identity.manage` 还能改变关联与合并，应只授予平台运维/身份治理角色。
- 租户管理员（`admin/v1` 会话或租户服务凭据）不能调用 `/platform/v1/**`；平台 API 也不接受“租户范围过滤”来降权。平台与租户管理面是两条独立授权路径。
- 所有变更应记录平台审计：操作者、目标身份、租户/用户、合并来源与目标、结果。合并与解除关联尤其需要可追溯。
- 暂停会在服务端撤销关联账号的会话与 refresh token，并阻止新令牌签发，但**不会**删除凭证或 MFA；不要把“已暂停”当成账号已归档或已删除。激活不会恢复已撤销的会话，必须让用户重新认证。
- 删除 membership 不等于删除账号；不要向用户宣称账号已被删除。
- 平台 API 不应开放给浏览器跨域调用；CORS 与网络策略应限制在可信服务端。
- 传输必须 TLS；不要记录 `Authorization`、access/refresh token、授权码或 PKCE verifier。

## 7. 迁移与邮箱关联

平台按以下语义维护成员关系；具体迁移脚本与 Go 实现仍以核心平台身份工作为准。

1. **新账号与邮箱关联策略**
   - `ATRIUM_PLATFORM_EMAIL_LINK_POLICY=all`：未归档的新账号始终按规范化邮箱复用或创建目录行，`link_source=email`。
   - `ATRIUM_PLATFORM_EMAIL_LINK_POLICY=verified`（默认）：仅当账号邮箱已验证（`app_user.email_verified_at` 非空）时按邮箱复用；未验证账号获得独立的占位目录行（`link_source=unverified`），仍可签发令牌，不会被留成“无身份”账号。
   - `ATRIUM_PLATFORM_EMAIL_LINK_POLICY=manual`：完全不做邮箱自动关联，每个账号获得独立目录行（`link_source=manual`），由运营人员显式关联或合并。
   - 目录邮箱索引是普通查找索引：`verified`/`manual` 允许同一规范化邮箱存在多个目录行，直到验证合并或人工合并收敛。
   - 自助验证邮箱时，服务端标记 `email_verified_at`；在 `verified` 策略下把该账号的私有占位身份安全合并到该邮箱已有的目录行（只移动成员关系，不丢失成员，不留下空壳），并写入 `platform.identity.email.confirmed` 审计。共享身份不整体搬运：只重指向当前账号。
   - 修改邮箱会清空 `email_verified_at`。`verified` 策略下未重新验证前不会移动目录主邮箱；`all` 策略保持原有“仅当无其他身份占用且所有活跃成员一致时移动”的规则；`manual` 不自动移动。
2. **治理链接与共享凭据**
   - 邮箱自动关联建立目录成员关系。关联一旦成立，所有关联账号的密码登录、密码历史、TOTP、WebAuthn、恢复码与锁定状态都以该身份的凭据主账号为准；会话仍属于本次登录的目标租户账号。
   - 邮箱相同只是平台治理层的关联依据，不是自然人证明。共享邮箱、邮箱回收、改名或历史脏数据都可能造成错链；错链意味着错误的账号被纳入共享凭据，因此关联属于高权限治理操作。
   - 自动关联**不构成授权**：应用不能因为两个账号 `platform_id` 相同就授予跨租户数据访问。
3. **纠错与重复身份治理**
   - 错链：通过 `DELETE /platform/v1/identities/{identityID}/memberships/{tenantID}/{userID}` 解除目录关联，再挂到正确身份；解除关联不触碰租户账号。
   - 同一人因不同邮箱被拆成多个身份：由运营人员审核后执行 merge；来源变墓碑，membership 重指向目标。合并不可通过本契约撤销。
   - 账号已关联到其他身份时，新增关联返回 `409 membership_exists`；必须先解除原关联或按治理流程合并，不能静默改绑。
4. **Claim 上线**
   - 新签发的 ID token / userinfo 包含 `platform_id`。
   - 已签发的 access/ID token 不会追溯修改；应用刷新或重新认证后获得新 claim。
   - 不要把缺少 `platform_id` 的旧 token 判为失效，除非应用明确要求；需要跨租户关联时再触发刷新。
5. **回滚**
   - 停止写入平台身份字段，保留表与 membership 以便再次启用。
   - 关闭 `platform_id` 签发需与依赖方协调；已消费的关联数据不能假设自动消失。
   - 任何回滚都不应删除租户账号或凭证。

## 7.1 管理控制台

持有 `platform.identity.read` 的运营账号可在管理后台“平台身份”（`/console/platform/identities`）使用同一套契约：筛选、上一页/下一页（`before` 与 `cursor` 互斥）、批量激活/暂停（最多 100 个，已合并身份跳过并回报计数）、筛选感知的 CSV 导出（UTF-8 BOM、RFC 4180、公式转义、10000 行上限）以及合并影响预览。暂停确认与结果通知会明确说明：暂停撤销关联账号的会话与刷新令牌，激活不会恢复这些会话。所有写操作要求 `platform.identity.manage`、控制台 CSRF 与会话多因素策略，并复用管理 API 的审计/领域事件助手。

![平台身份控制台列表（示例数据，1440px 宽度）](assets/platform-identity-console.png)

## 8. 限制

- 本契约没有“取消合并”“删除平台身份”“批量合并”端点；合并是单向墓碑。
- 没有按租户过滤身份列表的查询参数；该 API 面向平台治理，不是租户目录 API。
- 关联账号切换只复用已经认证的会话；它不会改变共享凭据、角色或租户账号状态，也不会绕过目标租户的 MFA 策略。
- 共享凭据以凭据主账号为唯一来源。非主账号上历史上存在的口令哈希、TOTP、WebAuthn 或恢复码不会迁移、合并或删除，但在关联期间**不再用于认证**；解除关联后该账号恢复使用自己的凭据状态。
- SSO/SCIM 等没有本地口令的关联账号不会被优先选为凭据主账号；若整个身份都没有本地口令，口令登录显式失败，需管理员先通过重置接口设置口令。
- 同租户内同一身份关联多个账号时，WebAuthn discoverable 登录会为一次断言选择最早关联的 active 账号作为目标会话；控制台切换要求显式目标账号。
- 同一 `platform_id` 在同一租户关联多个账号时，OIDC 链接感知 SSO 只能按用户名/用户 ID 确定性选择其中一个；控制台切换则要求明确的目标账号。
- 成员关系集合不分页；若未来出现超大成员集合，需要新增分页契约而不是静默截断。
- 平台状态不级联到租户账号状态或共享凭据；但 `suspended` 会撤销关联账号的会话与 refresh token，并让现有访问令牌在服务端校验中失效。
- 停用/归档凭据主账号会自动迁移到最早的有口令 active 关联账号，其次才是无口令 active 关联账号；若没有 active 关联账号，认证显式失败。停用普通关联账号不会停用共享凭据，也不会影响其他关联账号。
- 邮箱自动关联受 `ATRIUM_PLATFORM_EMAIL_LINK_POLICY` 控制；非 `all` 策略会产生同邮箱的多个目录行，需要验证合并或人工合并收敛，不要假设邮箱在目录中始终唯一。
- 自动关联只依据规范化邮箱与验证状态，且只覆盖未归档账号；没有手机号、员工号、证件等匹配。共享/回收邮箱、账号归档或邮箱变更都可能造成错链或身份拆分，必须通过解除 membership 或 merge 人工纠正。
- 邮箱自动关联是目录治理行为，但关联后确实会统一凭据；因此必须把关联、合并与解除关联视为特权操作，不能把 `platform_id` 或相同邮箱当作跨租户访问许可。
- 身份级 MFA 策略不存在：是否需要 MFA 仍按目标租户与目标账号角色计算，只是因子材料来自共享主账号。
- 没有 SCIM 或批量导入接口。
- `primary_email`/`display_name` 的更新与来源优先级尚未在本契约中定义；不要在实现前假设它们会跟随某个租户账号自动同步。
- Go 服务端实现、迁移、审计与端到端测试已在本仓库交付；OIDC 发现文档的 `platform_id` 与 policy 已接入，变更时仍需同步契约、OpenAPI、SDK 与测试。

## 9. 集成核对清单

- [x] OpenAPI 的路径、状态码、响应体与实现一致。
- [x] `platform_id` 已加入发现文档 `claims_supported`，并在 ID token 与 userinfo 中签发。
- [x] `sub` 仍为租户用户 ID；授权判断仍使用租户范围 roles/permissions。
- [x] 平台权限 `platform.identity.read` / `platform.identity.manage` 与租户管理员路径隔离。
- [x] merge 的 membership 重指向、墓碑、幂等与并发错误符合本契约。
- [x] 控制台账号切换与 OIDC 链接感知 SSO 只在 active 平台身份、active 目标账号/租户、满足目标 MFA 策略时复用已认证会话，并分别审计 `session.tenant_switched` / `session.tenant_sso`。
- [x] 新账号按 `ATRIUM_PLATFORM_EMAIL_LINK_POLICY` 关联，`link_source` 为 `email`/`unverified`/`manual`。
- [x] 暂停在同一事务内撤销会话与 refresh token，现有 access token 在自省与用户信息接口失效，激活不恢复会话。
- [x] 审计记录覆盖 add/remove/status/merge；登录、密码修改与重置审计同时记录目标账号与 `credential_user_id`。
- [x] 每个平台身份有唯一凭据主账号；关联账号共享口令、MFA、恢复码与锁定状态，角色、账号状态与会话仍按租户隔离。
- [x] TypeScript SDK 的响应类型与最终实现一致；变更时先更新契约再改 SDK。
