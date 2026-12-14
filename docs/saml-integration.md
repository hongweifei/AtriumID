# SAML 2.0 身份提供方接入指南

Atrium 账号服务器可以同时作为 OIDC 与 SAML 2.0 身份提供方（IdP）。本文面向接入 Atrium 的 SAML 服务提供方（SP）负责人与租户管理员，说明元数据、单点登录、单点登出、NameID、属性映射与安全边界。

本版本只支持 **SP 发起**（SP-initiated）的 Web SSO 与 SLO，不提供 IdP 发起登录、属性查询、加密断言、SAML 1.1 或 SOAP 后通道登出。SAML 应用不参与跨租户登录：断言只来自当前租户的目录账号。

## 1. 启用与签名材料

SAML 断言、元数据与登出响应都使用同一套 IdP 密钥签名，算法为 SHA-256（RSA 或 ECDSA）。

- 默认沿用进程 TLS 证书与私钥：`ATRIUM_TLS_CERT_FILE` / `ATRIUM_TLS_KEY_FILE`。
- 需要独立密钥时设置 `ATRIUM_SAML_CERT_FILE` / `ATRIUM_SAML_KEY_FILE`，两者必须同时设置。
- `ATRIUM_SAML_ENABLED=true` 时，缺少或无法解析签名材料会**阻止服务启动**；未显式设置时，不可用的材料会将 SAML 关闭并在日志中告警。
- 控制台 `/console/saml` 显示 IdP 元数据地址与当前签名证书。轮换密钥后应让 SP 重新导入元数据。

## 2. 端点

以租户 `acme` 与签发者 `https://id.example.com` 为例：

| 用途 | 端点 |
| --- | --- |
| IdP 元数据 | `GET /saml/acme/metadata` |
| SSO（HTTP-Redirect / HTTP-POST） | `GET\|POST /saml/acme/sso` |
| SLO（HTTP-Redirect / HTTP-POST） | `GET\|POST /saml/acme/slo` |
| 管理控制台 | `/console/saml` |

元数据是携带 enveloped XML 签名的 `EntityDescriptor`，包含：

- `EntityID`：元数据地址本身。
- `SingleSignOnService`：同一 `/sso` 地址的 HTTP-Redirect 与 HTTP-POST 两种绑定。
- `SingleLogoutService`：同一 `/slo` 地址的 HTTP-Redirect 与 HTTP-POST 两种绑定。
- `KeyDescriptor use="signing"`：IdP 签名证书（base64 DER）。
- 支持的 NameID 格式：persistent、emailAddress、unspecified。

SP 应导入元数据，或在 SP 侧手工填写 Entity ID、SSO/SLO 地址和签名证书。

## 3. 控制台登记 SP

租户管理员（权限 `saml.sp.read` / `saml.sp.manage`）在 `/console/saml` 登记：

| 字段 | 说明 |
| --- | --- |
| Entity ID | SP 的唯一标识，通常是其元数据 URL 或 URN；租户内唯一 |
| 名称 | 仅用于展示 |
| ACS 地址 | Assertion Consumer Service，必须是绝对 `https` 地址，且不能带 query 或 fragment；生产环境不接受 `http` |
| SLO 地址 | 可选，SP 的 SingleLogoutService 地址，规则同 ACS |
| SP 签名证书 PEM | 可选。配置后 IdP 要求 AuthnRequest 签名并用该证书校验；留空则接受未签名 AuthnRequest |
| NameID 格式 | `persistent`（账号 UUID）、`email` 或 `username` |
| 属性映射 | JSON 对象，见第 5 节 |
| 状态 | 停用后该 Entity ID 的请求一律拒绝 |

所有变更要求 CSRF 令牌与租户多因素策略，并写入审计日志：`saml.sp.created`、`saml.sp.updated`、`saml.sp.deleted`。

**ACS 白名单**：断言只发送到登记表里的 ACS 地址。AuthnRequest 里的 `AssertionConsumerServiceURL` 必须与登记值一致（或使用默认 ACS）；请求无法把响应引向任意 URL。

## 4. 登录与登出流程

### 4.1 SP 发起单点登录

1. SP 生成 `AuthnRequest`，`Issuer` 填登记的 Entity ID，`Destination` 填元数据里的 SSO 地址，`AssertionConsumerServiceURL` 填登记的 ACS。
2. 浏览器通过 HTTP-Redirect 或 HTTP-POST 把请求送到 `/saml/{tenant}/sso`。
3. IdP 校验请求版本、`IssueInstant`、`Destination`、Entity ID、ACS 白名单、SP 证书与签名；XML 签名按引用元素解析，拒绝 XML 签名包装。
4. 未登录时浏览器被送到租户登录页（`/console/login`），登录成功后回到原来的 SSO URL。HTTP-POST 请求会以一次性服务端令牌保留 5 分钟，登录后恢复；令牌绑定租户且只可使用一次。
5. 已登录时 IdP 生成签名 `Response`，把浏览器自动 POST 到登记的 ACS。
6. SP 校验响应签名、`InResponseTo`、`Destination`、受众、`NotOnOrAfter`、`Recipient`，再建立本地会话。

`RelayState` 由 IdP 原样回传，但 IdP 不解释其内容。

### 4.2 SP 发起单点登出

SP 向 `/saml/{tenant}/slo` 发送**必须签名**的 `LogoutRequest`，`Issuer` 为登记的 Entity ID，`NameID` 与 `SessionIndex` 必须匹配当前 IdP 会话。校验通过后：

1. 撤销当前浏览器会话并清除会话 Cookie；
2. 向 SP 的 SLO 地址发送签名的 `LogoutResponse`（优先使用请求到达时的绑定）；
3. 写入 `saml.slo.logout` 审计。

请求中的 `NameID` 或 `SessionIndex` 与当前会话不匹配时不会撤销会话，`LogoutResponse` 返回 Requester/Responder 状态。此版本不做跨 SP 的登出传播。

## 5. NameID 与属性

`NameID` 由 SP 登记选择：

| 格式 | 取值 |
| --- | --- |
| `persistent` | 租户账号 UUID，格式 `urn:oasis:names:tc:SAML:2.0:nameid-format:persistent` |
| `email` | 账号邮箱，格式 `urn:oasis:names:tc:SAML:1.1:nameid-format:emailAddress` |
| `username` | 账号用户名，格式 `urn:oasis:names:tc:SAML:1.1:nameid-format:unspecified` |

属性映射把逻辑字段映射成 SAML 属性名。默认映射：

```json
{
  "user_id": "uid",
  "username": "username",
  "email": "email",
  "display_name": "displayName",
  "roles": "roles",
  "org_units": "orgUnits"
}
```

- 值设为空字符串即关闭该属性。
- 允许的逻辑键为 `name_id`、`user_id`、`username`、`email`、`display_name`、`roles`、`org_units`；`name_id` 默认不重复发送，其他键会被控制台拒绝。
- `roles` 只返回**当前租户**内生效的角色键（用户、用户组、组织单元绑定），不包含 OIDC 客户端级应用角色，也不跨租户。
- `org_units` 返回用户的组织路径（例如 `/engineering/platform`）。
- 属性使用 `urn:oasis:names:tc:SAML:2.0:attrname-format:basic` 格式。

断言同时包含标准协议字段：`Issuer`、`Subject`（NameID 与 Bearer SubjectConfirmation）、`Conditions`（`NotBefore`、`NotOnOrAfter`、`AudienceRestriction` 为 SP Entity ID）、`AuthnStatement`（`SessionIndex` 为 IdP 会话 ID，`AuthnInstant` 为本次认证时间）。

## 6. 安全边界与限制

- 签名：IdP 从不使用 `none` 算法；拒绝 SHA-1 签名。
- AuthnRequest：SP 登记证书后，未签名或签名无效的请求一律拒绝；签名覆盖 `Destination`、`IssueInstant`、版本与 ID。
- XML 处理：先验证 XML 结构预算与签名引用，再从签名覆盖的内容重新解析消息，防止签名包装与实体膨胀。
- 时间：`IssueInstant` 与 `NotOnOrAfter` 使用服务端时钟，允许既有 OIDC 配置的时钟偏差；过期请求拒绝。
- ACS：只使用登记 URL，请求中的 ACS URL 必须精确匹配，不支持 HTTP-Artifact 与任意重定向。
- 会话：断言只对已登录、状态为 `active`、且属于该租户的账号签发；未登录只会回到租户登录页。
- 登录页回跳：只接受以 `/saml/` 开头的本地路径，避免开放重定向；登录完成后再次校验租户前缀。
- 停用 SP 或租户暂停后，新请求立即失败；已签发断言的有效期由 SP 的本地策略决定。
- 当前不支持：ForceAuthn 重新认证、IsPassive、加密断言、IdP 发起登录、属性查询、跨租户身份、SAML 1.1 与 SOAP SLO。

## 7. 故障排查

| 现象 | 排查 |
| --- | --- |
| 400 Bad Request | 检查 Entity ID 是否登记、SP 是否启用、ACS 是否精确匹配、SP 证书是否与签名密钥配对、请求是否过期 |
| 登录后回到登录页 | 检查账号状态、租户是否暂停、浏览器是否允许 `atrium_session` Cookie |
| SP 校验签名失败 | 从 `/saml/{tenant}/metadata` 重新导入 IdP 证书；确认 SP 使用登记的 ACS |
| 控制台看不到 SAML 应用 | 确认角色拥有 `saml.sp.read`，且服务启动日志没有 “SAML identity provider disabled” |
