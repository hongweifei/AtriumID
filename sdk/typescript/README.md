# Atrium Platform TypeScript SDK

Typed server-side client for the Atrium platform identity API, plus framework-
neutral OIDC helpers (discovery, PKCE S256, authorization URL, code exchange,
refresh, UserInfo, ID-token parsing).

The contract is defined by [`docs/platform-identity.md`](../../docs/platform-identity.md)
and [`docs/openapi/platform-identity.yaml`](../../docs/openapi/platform-identity.yaml).
This package currently ships with the repository; it is not published to a
registry.

> **Security warning**
>
> Platform admin/service tokens (`platform.identity.read`,
> `platform.identity.manage`) grant cross-tenant directory access and are
> **server-side only**. Never embed an admin token in a browser bundle, mobile
> app, desktop app, URL, log line, or analytics event. Browser applications use
> the OIDC authorization-code + PKCE flow with a public tenant client and never
> receive a client secret.

## Requirements

- Node.js 20 or newer (the SDK itself has no runtime dependencies).
- npm 10+ (the lockfile was generated with npm 11).

## Install

From this directory:

```sh
npm ci
```

`npm install` also works while developing.

## Build, typecheck, test

```sh
npm run typecheck   # strict TypeScript, source and tests
npm run test        # vitest, mocked fetch, no network
npm run build       # emits dist/ with declarations
```

## Platform admin client

```ts
import {
  AtriumPlatformClient,
  AtriumProblemError,
  type PlatformIdentity,
} from "@atrium/platform-sdk";

const client = new AtriumPlatformClient({
  baseUrl: "https://identity.example.com",
  adminToken: process.env.ATRIUM_ADMIN_TOKEN!,
});

const page = await client.listIdentities({
  query: "alice",
  status: "active",
  limit: 50,
});

for (const identity of page.identities) {
  console.log(identity.id, identity.primary_email, identity.status);
}

const memberships = await client.listMemberships(page.identities[0]!.id);
```

Inject `fetch` when running on a runtime with a custom HTTP stack, or in tests:

```ts
const client = new AtriumPlatformClient({
  baseUrl: "https://identity.example.com",
  adminToken: token,
  fetch: (input, init) => myFetch(input, init),
});
```

The token is sent only as `Authorization: Bearer …`. It is never added to a
URL, included in path segments, or written to an error message by this library.

### Methods

| Method | HTTP |
| --- | --- |
| `listIdentities({ query?, status?, limit?, cursor? })` | `GET /platform/v1/identities` |
| `iterateIdentities(params?)` | cursor walk over `GET /platform/v1/identities` |
| `getIdentity(identityId)` | `GET /platform/v1/identities/{identityID}` |
| `listMemberships(identityId)` | `GET /platform/v1/identities/{identityID}/memberships` |
| `addMembership(identityId, input)` | `POST /platform/v1/identities/{identityID}/memberships` |
| `removeMembership(identityId, tenantId, userId)` | `DELETE /platform/v1/identities/{identityID}/memberships/{tenantID}/{userID}` |
| `setIdentityStatus(identityId, "active" \| "suspended")` | `POST /platform/v1/identities/{identityID}/status` |
| `mergeIdentities({ source_id, target_id })` | `POST /platform/v1/identities/merge` |

`limit` must be an integer from 1 to 100; the server default is 50. The cursor
is opaque—do not decode or construct one.

### Pagination

```ts
for await (const identity of client.iterateIdentities({ status: "active" })) {
  await indexIdentity(identity);
}
```

The iterator follows `next_cursor` until `null` and raises `AtriumProtocolError`
if a cursor does not advance.

### Errors

Non-2xx responses become `AtriumProblemError`, exposing the RFC 7807 problem:

```ts
try {
  await client.setIdentityStatus(identityId, "suspended");
} catch (error) {
  if (error instanceof AtriumProblemError) {
    console.error(error.status, error.code, error.problem.detail);
  }
}
```

- `AtriumProblemError` — API returned a problem document (or a non-JSON error
  body mapped to `about:blank`).
- `AtriumTransportError` — no HTTP response (DNS, TLS, offline, abort).
- `AtriumProtocolError` — empty or invalid JSON success body, cursor loop.

`removeMembership` resolves to `undefined` on `204 No Content`.

## Browser OIDC flow (PKCE S256)

Use the tenant's public client. `platform_id` links the resulting session to the
same person across tenants; `sub` remains the tenant user ID.

```ts
import {
  buildAuthorizationUrl,
  createPkcePair,
  exchangeAuthorizationCode,
  fetchOidcDiscovery,
  fetchUserInfo,
} from "@atrium/platform-sdk";

const issuer = "https://identity.example.com";
const discovery = await fetchOidcDiscovery(fetch, issuer);

const pkce = await createPkcePair();
const state = crypto.randomUUID();
const nonce = crypto.randomUUID();
sessionStorage.setItem("oidc", JSON.stringify({ pkce, state, nonce }));

window.location.assign(
  buildAuthorizationUrl({
    authorizationEndpoint: discovery.authorization_endpoint,
    clientId: "atrium-web",
    redirectUri: `${window.location.origin}/callback`,
    codeChallenge: pkce.challenge,
    state,
    nonce,
    scopes: ["openid", "profile", "email"],
  }),
);
```

On the callback, verify `state`, then exchange the code:

```ts
const tokens = await exchangeAuthorizationCode({
  fetch,
  tokenEndpoint: discovery.token_endpoint,
  clientId: "atrium-web",
  code,
  codeVerifier: pkce.verifier,
  redirectUri: `${window.location.origin}/callback`,
});

const userInfo = await fetchUserInfo(
  fetch,
  discovery.userinfo_endpoint,
  tokens.access_token,
);

if (!userInfo.platform_id) {
  // Legacy token: force re-authentication/refresh before cross-tenant linking.
}
```

ID token parsing is available through `decodeIdTokenClaims`. It **does not
verify** the signature, issuer, audience, expiry, or nonce; use a verified JWT
library for trust decisions and read `platform_id` from its validated claims.

`refreshAccessToken` performs a public-client refresh with the rotating refresh
token. No helper accepts or sends a `client_secret`.

## Types

`PlatformIdentity`, `IdentityMembership`, `IdentityPage`, `MembershipList`,
`AddMembershipInput`, `MergeIdentitiesInput`, `ProblemDetails`, `AtriumUserInfo`,
`AtriumIdTokenClaims`, `OidcDiscoveryDocument`, `OidcTokenResponse`, and the
related option types are exported from the package root.

## Limitations

- Directory suspension is not tenant credential/MFA/session revocation; tenant
  accounts keep their own status.
- The platform API contract and this SDK are authoritative artifacts; the Go
  implementation is tracked separately. Reconcile with the core platform
  identity changes at integration if endpoint shapes move.
- Tokens issued before platform identity backfill may omit `platform_id`; a
  refresh or re-authentication is required.
