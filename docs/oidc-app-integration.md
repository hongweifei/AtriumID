# OIDC 应用接入指南

本文面向接入 Atrium 账号服务的后端服务、单页应用与移动应用负责人。Atrium 提供标准 OIDC 授权码流程、PKCE、刷新令牌轮换、RP 主动登出、后通道登出、动态客户端注册（RFC 7591）和客户端级应用角色。

> 本文只描述 OIDC 接入。SAML 2.0 接入见 [`docs/saml-integration.md`](saml-integration.md)。

## 1. 发现与端点

从发现文档获取全部端点：

```
GET https://id.example.com/.well-known/openid-configuration
```

与接入相关的端点：

| 用途 | 端点 |
| --- | --- |
| 授权 | `/authorize` |
| 令牌 | `/token` |
| 用户信息 | `/userinfo` |
| 发现 | `/.well-known/openid-configuration` |
| JWKS | `/jwks.json` |
| 登出 | `/logout` |
| 撤销 | `/revoke` |
| 内省 | `/introspect` |
| 动态注册 | `/register` |

控制台的“客户端”页面会直接显示当前部署的发现地址，并提供客户端配置、密钥轮换、注册令牌和应用角色管理入口。

客户端由租户管理员在 `/console/clients` 注册，或使用租户初始访问令牌调用动态注册端点。`client_id` 创建后不可修改；`redirect_uri` 必须与注册值完全一致。

回调地址规则：

- 必须是绝对地址。机密客户端只接受 `https`；仅回环地址允许使用 `http`：`localhost`、`127.0.0.1`、`[::1]`。
- 公共客户端还可以注册自定义 scheme 回调（例如 `myapp://callback`、`com.example.app:/oauth2redirect`）：scheme 必须小写，必须包含非空回调目标，不能包含片段（`#`）、用户信息或通配符。
- 保留或危险 scheme（`http`、`https`、`javascript`、`data`、`file`、`vbscript`、`about`、`blob`、`filesystem`、`urn`、`mailto`、`tel`、`sms`）不能作为自定义 scheme。
- 回调地址按注册字符串精确匹配，不做通配符或前缀匹配。
- `post_logout_redirect_uris` 对公共客户端遵循相同的自定义 scheme 规则；`backchannel_logout_uri` 始终只能使用 `https` 或回环 `http`。

授权类型允许值为 `authorization_code`、`refresh_token` 和 `client_credentials`。范围允许值为 `openid`、`profile`、`email`、`offline_access`、`atrium.admin`、`authorization` 和 `atrium.service`。可代表用户授权的客户端（注册了 `authorization_code` 或 `refresh_token`）必须注册 `openid`；仅使用 `client_credentials` 的机器客户端不需要 `openid`。`offline_access` 需要同时注册 `refresh_token`。

`client_credentials` 仅限机密客户端。仅使用 `client_credentials` 的客户端不需要回调地址；只要注册了 `authorization_code`，仍至少需要一个回调地址。

## 2. 后端服务（机密客户端）

机密客户端持有 `client_secret`，在令牌端点使用 `client_secret_basic`（推荐）或 `client_secret_post` 认证。授权码流程仍然建议携带 PKCE。

1. 生成 `state`、`nonce` 和 PKCE 的 `code_verifier` / `code_challenge`（S256）。
2. 将用户浏览器重定向到授权端点。
3. 校验 `state`，用 `code` 和 `code_verifier` 换取令牌。
4. 校验 ID Token 的签名、`iss`、`aud`、`exp` 和 `nonce`。

```
https://id.example.com/authorize
  ?response_type=code
  &client_id=my-backend
  &redirect_uri=https%3A%2F%2Fapp.example.com%2Foidc%2Fcallback
  &scope=openid%20profile%20email%20offline_access
  &state=<random>
  &nonce=<random>
  &code_challenge=<S256>
  &code_challenge_method=S256
```

令牌请求：

```bash
curl -sS https://id.example.com/token \
  -u "$CLIENT_ID:$CLIENT_SECRET" \
  -d grant_type=authorization_code \
  -d code="$CODE" \
  -d redirect_uri=https://app.example.com/oidc/callback \
  -d code_verifier="$CODE_VERIFIER"
```

响应包含 `access_token`、`token_type`、`expires_in`、`id_token`、`scope`，注册了 `offline_access` 时还包含 `refresh_token`。

### 刷新令牌轮换

每个 `refresh_token` 只能使用一次。刷新成功后必须保存新返回的 `refresh_token`。重复使用已轮换的令牌会被视为泄露，Atrium 会撤销整个轮换家族（同一会话派生的全部刷新令牌），客户端必须重新登录。

```bash
curl -sS https://id.example.com/token \
  -u "$CLIENT_ID:$CLIENT_SECRET" \
  -d grant_type=refresh_token \
  -d refresh_token="$REFRESH_TOKEN"
```

刷新令牌不会延长绝对有效期；过期、账号禁用或会话撤销后必须重新认证。

## 3. 单页应用（公共客户端）

浏览器应用不能安全保存 `client_secret`，因此注册为公共客户端，只使用授权码 + PKCE：

- `token_endpoint_auth_method` 为 `none`。
- 必须使用 `code_challenge_method=S256`。
- 不使用刷新令牌，或仅在能够安全存储的前提下使用。默认建议仅保留短时访问令牌，通过会话 Cookie 或静默重新授权续期。
- 不要把令牌写入 `localStorage`；优先放在内存中，并使用 `state` 防 CSRF、严格校验 `redirect_uri`。

公共客户端的授权请求与机密客户端一致，但令牌请求不带客户端密钥：

```bash
curl -sS https://id.example.com/token \
  -d grant_type=authorization_code \
  -d client_id=my-spa \
  -d code="$CODE" \
  -d redirect_uri=https://app.example.com/callback \
  -d code_verifier="$CODE_VERIFIER"
```

`docs/typescript` 是仓库内既有的 SDK；`sdk/oidc-app-example/client.ts` 提供一个不依赖第三方包的参考实现，展示 PKCE、令牌交换和刷新轮换。

## 4. 移动应用

移动应用视为公共客户端：

- 使用系统浏览器（ASWebAuthenticationSession / Custom Tabs），不要使用内嵌 WebView。
- 使用 PKCE S256；公共客户端始终强制 PKCE。
- 优先使用 Universal Links / App Links（https）回调；公共客户端也可以注册自定义 scheme 回调（如 `myapp://callback`），按注册字符串精确匹配。
- 令牌保存在系统钥匙串，不写入普通文件或日志。
- 登出时同时清理本地令牌并调用 RP 主动登出。

### 自定义 scheme 回调

- 自定义 scheme 仅对公共客户端开放，机密客户端只能使用 `https` 或回环 `http`。
- scheme 必须使用小写字母，并符合 RFC 3986；例如 `myapp://callback`、`com.example.app:/oauth2redirect`。
- 不支持通配符、前缀匹配、片段（`#`）或用户信息；配置必须与注册字符串完全一致。
- 自定义 scheme 可能被同设备上的其他应用劫持。不要在回调 URL 中传递敏感数据，必须校验 `state`，敏感操作要求重新认证，并尽量缩短授权码和访问令牌的有效期。
- `post_logout_redirect_uris` 同样支持公共客户端的自定义 scheme；`backchannel_logout_uri` 仍必须是 `https` 或回环 `http`。

## 4.1 机器对机器（客户端凭证）

后台服务、定时任务或服务网格中的调用方可以用 `client_credentials` 获取只代表服务自身的访问令牌。该流程没有用户参与：

- 客户端必须是机密客户端，并注册 `client_credentials`；公共客户端不能使用该授权类型。
- 只使用该授权的客户端不需要回调地址，也不需要 `response_types`。
- 服务端不会签发 ID Token 或刷新令牌，也不会返回 `sid`、`platform_id`、用户资料、角色或 `app_roles`。
- `openid` 不是必需范围；建议注册 `atrium.service`，用它标识服务对服务访问。该范围本身不授予管理 API 权限。
- 请求 `offline_access` 会返回 `invalid_scope`，因为该授权不产生刷新令牌。

令牌请求：

```bash
curl -sS https://id.example.com/token \
  -u "$CLIENT_ID:$CLIENT_SECRET" \
  -d grant_type=client_credentials \
  -d scope="atrium.service"
```

`scope` 可省略，此时使用客户端注册的全部范围；显式请求的范围必须是注册范围的子集。响应示例：

```json
{
  "access_token": "...",
  "token_type": "Bearer",
  "expires_in": 900,
  "scope": "atrium.service"
}
```

访问令牌的 `sub` 是 `client_id`，并包含 `client_id`、`tenant_id`、`scope`、`iss`、`aud`、`exp`、`iat` 和 `jti`。额外的 `subject_type` 为 `client`，用于区分机器令牌与用户令牌。不要把这些令牌当作某个用户身份使用，也不要访问 `/userinfo`：该端点会以 `403 insufficient_scope` 拒绝客户端凭证令牌。

服务端应把 `client_secret` 放在密钥管理系统中，不要写入镜像、命令行历史或仓库。客户端被删除或移除 `client_credentials` 授权后，已签发的令牌在内省时不再为 active；也可以调用 `/revoke` 主动撤销，客户端必须与该令牌的 `client_id` 一致。

服务端自检示例：

```bash
curl -sS https://id.example.com/introspect \
  -u "$CLIENT_ID:$CLIENT_SECRET" \
  -d token="$ACCESS_TOKEN"
```

活跃的机器令牌返回 `active: true`、`client_id`、`tenant_id`、`scope`、`sub` 和 `subject_type: "client"`，不包含会话或平台身份检查。令牌被撤销、客户端被删除或授权被移除后返回 `active: false`。

动态注册服务专用客户端（无需回调地址）：

```bash
curl -sS https://id.example.com/register \
  -H "Authorization: Bearer $REGISTRATION_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "client_name": "报表同步服务",
    "grant_types": ["client_credentials"],
    "token_endpoint_auth_method": "client_secret_basic",
    "scope": "atrium.service"
  }'
```

`token_endpoint_auth_method=none` 不能与 `client_credentials` 一起使用。

## 5. 登出

RP 主动登出：

```
GET /logout?id_token_hint=<id_token>&client_id=<client_id>&post_logout_redirect_uri=<registered_uri>&state=<state>
```

- `post_logout_redirect_uri` 必须已在该客户端的“登出后回调地址”中注册。
- 登出会撤销当前会话及该会话的全部刷新令牌。
- 注册了后通道登出地址的客户端会收到签名登出令牌（`sid` / `sub`），应据此清理本地会话。

## 5.1 跨租户账号切换与会话复用

同一自然人通过平台身份关联多个租户账号后，Atrium 可以在两个场景复用已认证会话：

- 用户在 `/console/accounts` 查看并切换到同一平台身份下的其他 active 租户账号；切换撤销当前租户会话与 refresh token，并为目标账号建立新会话。审计 `session.tenant_switched`。
- 用户浏览器已有租户 A 的会话，而授权请求属于租户 B 的已注册客户端时，服务端可为 B 中已关联的 active 账号建立会话并替换 session cookie，然后继续原授权请求。审计 `session.tenant_sso`。

OIDC SSO 仅在以下条件全部满足时发生：

- 没有 `prompt=login`，且会话仍满足 `max_age`。
- 当前账号的平台身份为 `active`。
- 目标租户与目标账号均为 active、已关联，且客户端属于目标租户。
- 目标租户的 MFA 策略可由当前会话的 `amr` 满足（按目标账号的角色计算）。

否则回退到目标租户的正常登录；平台身份 suspended、目标账号 disabled/archived、无关联或 MFA 不满足时不会静默切换。

会话切换不会改变共享凭据：同一平台身份只用一个凭据主账号的口令、TOTP/WebAuthn、恢复码与锁定状态，目标账号的角色、权限与账号状态仍独立；若目标租户要求 MFA 而当前会话未满足，用户必须在目标租户使用共享因子重新完成验证。应用仍须按 `sub` + `tenant_id` 授权；`platform_id` 相同不代表跨租户数据访问。

使用口令登录任一关联账号时，服务端校验的是该平台身份凭据主账号的口令与多因素因子，但会话仍属于本次目标租户账号。修改密码或重置密码会撤销该身份下所有关联账号的旧会话；自助服务页会显示凭据同时作用于所有关联账号。

## 6. 范围与声明

| 范围 | 作用 |
| --- | --- |
| `openid` | 必需，启用 ID Token 与 `/userinfo` |
| `profile` | 姓名、用户名等资料声明 |
| `email` | 邮箱与 `email_verified` |
| `offline_access` | 允许签发刷新令牌（需 `refresh_token` 授权类型） |
| `atrium.admin` | 访问管理 API 的管理范围；仍需用户自身权限 |
| `atrium.service` | 标识服务对服务访问；本身不授予管理 API 权限，也不是用户身份 |
| `authorization` | 当部署以 scope 模式控制授权视图时，请求角色/组/组织/权限声明 |

用户授权流程（授权码与刷新令牌）的 ID Token 与访问令牌包含：

- 标准声明：`iss`、`sub`、`aud`、`exp`、`iat`、`nonce`、`auth_time`、`amr`、`acr`、`sid`。
- 租户与平台身份：`tenant_id`、`platform_id`。
- 授权视图（按部署策略）：`roles`、`groups`、`org_units`、`permissions`。
- 客户端应用角色：`app_roles`，仅包含当前请求客户端授予该用户的角色键。

`client_credentials` 令牌只包含 `sub`（客户端标识）、`client_id`、`tenant_id`、`scope`、`iss`、`aud`、`exp`、`iat`、`jti` 和 `subject_type: "client"`，不包含上述用户声明或 `app_roles`。

`/userinfo` 返回同样的身份声明，并同样包含 `app_roles`。

不要假设 `app_roles` 跨客户端存在。同一用户在不同客户端获得的 `app_roles` 是独立集合。

## 7. 动态客户端注册（RFC 7591）

租户管理员在控制台“客户端 → 初始访问令牌”中创建注册令牌。令牌只在创建时显示一次，可随时撤销。

注册请求必须携带 `Authorization: Bearer <initial-access-token>` 和 JSON 元数据：

```bash
curl -sS https://id.example.com/register \
  -H "Authorization: Bearer $REGISTRATION_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "client_name": "报表服务",
    "redirect_uris": ["https://reports.example.com/oidc/callback"],
    "post_logout_redirect_uris": ["https://reports.example.com/"],
    "grant_types": ["authorization_code", "refresh_token"],
    "response_types": ["code"],
    "token_endpoint_auth_method": "client_secret_basic",
    "scope": "openid profile email offline_access",
    "backchannel_logout_uri": "https://reports.example.com/oidc/backchannel"
  }'
```

成功返回 `201 Created`：

```json
{
  "client_id": "atr_...",
  "client_secret": "...",
  "client_id_issued_at": 1760000000,
  "client_secret_expires_at": 0,
  "client_name": "报表服务",
  "redirect_uris": ["https://reports.example.com/oidc/callback"],
  "post_logout_redirect_uris": ["https://reports.example.com/"],
  "grant_types": ["authorization_code", "refresh_token"],
  "response_types": ["code"],
  "token_endpoint_auth_method": "client_secret_basic",
  "scope": "openid profile email offline_access",
  "backchannel_logout_uri": "https://reports.example.com/oidc/backchannel"
}
```

- `client_secret` 只在这里返回一次，服务端只保存哈希。
- `token_endpoint_auth_method=none` 会创建公共客户端，此时没有 `client_secret`。
- 初始访问令牌决定客户端所属租户；请求无法选择其他租户。
- 未携带令牌、令牌未知或已撤销返回 `401 invalid_token`。
- 不安全的回调返回 `400 invalid_redirect_uri`；不支持的授权类型、响应类型、认证方式或范围返回 `400 invalid_client_metadata`。
- 当前最小实现不签发 RFC 7592 的 `registration_access_token`，客户端创建后由控制台管理。

## 8. 应用角色

应用角色属于单个客户端，用于表达“该应用内的角色”，例如 `report.viewer`、`billing.admin`。它们不同于租户 IAM 角色（`roles` 声明）。

管理方式：

1. 打开 `/console/clients`，进入目标客户端详情。
2. 在“应用角色”中创建角色（标识、名称、说明）。
3. 在“角色分配”中选择租户用户和角色完成绑定。
4. 删除角色会同时删除其绑定。

只有持有 `oidc.client.manage` 权限的租户管理员可以管理客户端与应用角色；普通用户不能自行授予应用角色。

令牌中的表现：

```json
{
  "sub": "用户标识",
  "client_id": "reports",
  "app_roles": ["billing.admin", "report.viewer"]
}
```

授权码、刷新令牌和 `/userinfo` 均按请求客户端解析 `app_roles`，不会混入其他客户端的角色。
