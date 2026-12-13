import { describe, expect, it } from "vitest";
import {
  AtriumOidcError,
  buildAuthorizationUrl,
  createPkceChallenge,
  createPkcePair,
  decodeIdTokenClaims,
  exchangeAuthorizationCode,
  fetchOidcDiscovery,
  fetchUserInfo,
  parseUserInfo,
  refreshAccessToken,
} from "../src/index.ts";
import {
  jsonResponse,
  recordingFetch,
  requestHeader,
  responseBody,
} from "./helpers.ts";

const VERIFIER = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk";
const CHALLENGE = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM";
const TOKEN_ENDPOINT = "https://identity.example.com/token";
const ACCESS_TOKEN = "access-token-should-not-leak";

function base64UrlEncode(value: string): string {
  const bytes = new TextEncoder().encode(value);
  let binary = "";
  for (const byte of bytes) {
    binary += String.fromCharCode(byte);
  }
  return btoa(binary)
    .replace(/\+/g, "-")
    .replace(/\//g, "_")
    .replace(/=+$/, "");
}

describe("PKCE", () => {
  it("computes the RFC 7636 S256 vector", async () => {
    await expect(createPkceChallenge(VERIFIER)).resolves.toBe(CHALLENGE);
  });

  it("creates a 43-character verifier and matching pair", async () => {
    const pair = await createPkcePair((size) => {
      const bytes = new Uint8Array(size);
      bytes.fill(7);
      return bytes;
    });

    expect(pair.verifier).toMatch(/^[A-Za-z0-9_-]{43}$/);
    expect(pair.method).toBe("S256");
    await expect(createPkceChallenge(pair.verifier)).resolves.toBe(
      pair.challenge,
    );
  });

  it("rejects malformed verifiers and challenges", async () => {
    await expect(createPkceChallenge("too-short")).rejects.toBeInstanceOf(
      AtriumOidcError,
    );
    expect(() =>
      buildAuthorizationUrl({
        authorizationEndpoint:
          "https://identity.example.com/authorize",
        clientId: "client",
        redirectUri: "https://app.example.com/callback",
        codeChallenge: "not-a-challenge",
      }),
    ).toThrow(AtriumOidcError);
  });
});

describe("authorization URL", () => {
  it("sets code + PKCE S256 parameters and preserves state and nonce", () => {
    const url = new URL(
      buildAuthorizationUrl({
        authorizationEndpoint:
          "https://identity.example.com/authorize?ui_locales=en",
        clientId: "atrium-console",
        redirectUri: "https://app.example.com/callback?next=%2Fhome",
        codeChallenge: CHALLENGE,
        state: "state-123",
        nonce: "nonce-456",
        scopes: ["openid", "profile", "email", "offline_access"],
        extraParams: { prompt: "consent" },
      }),
    );

    expect(url.origin + url.pathname).toBe(
      "https://identity.example.com/authorize",
    );
    expect(url.searchParams.get("response_type")).toBe("code");
    expect(url.searchParams.get("client_id")).toBe("atrium-console");
    expect(url.searchParams.get("code_challenge_method")).toBe("S256");
    expect(url.searchParams.get("code_challenge")).toBe(CHALLENGE);
    expect(url.searchParams.get("state")).toBe("state-123");
    expect(url.searchParams.get("nonce")).toBe("nonce-456");
    expect(url.searchParams.get("scope")).toBe(
      "openid profile email offline_access",
    );
    expect(url.searchParams.get("prompt")).toBe("consent");
    expect(url.searchParams.get("ui_locales")).toBe("en");
    expect(url.toString()).not.toContain("client_secret");
  });

  it("refuses reserved and secret-bearing extra parameters", () => {
    const base = {
      authorizationEndpoint: "https://identity.example.com/authorize",
      clientId: "client",
      redirectUri: "https://app.example.com/callback",
      codeChallenge: CHALLENGE,
    };

    expect(() =>
      buildAuthorizationUrl({
        ...base,
        extraParams: { client_secret: "secret" },
      }),
    ).toThrow(AtriumOidcError);
    expect(() =>
      buildAuthorizationUrl({
        ...base,
        extraParams: { code_challenge: CHALLENGE },
      }),
    ).toThrow(AtriumOidcError);
    expect(() =>
      buildAuthorizationUrl({
        ...base,
        extraParams: { client_id: "someone-else" },
      }),
    ).toThrow(AtriumOidcError);
  });
});

describe("token endpoint", () => {
  it("exchanges a code via a form POST without a client secret", async () => {
    const { fetch, requests } = recordingFetch(() =>
      jsonResponse({
        access_token: ACCESS_TOKEN,
        token_type: "Bearer",
        expires_in: 300,
        refresh_token: "refresh-token",
        id_token: "header.payload.signature",
        scope: "openid profile email",
      }),
    );

    const tokens = await exchangeAuthorizationCode({
      fetch,
      tokenEndpoint: TOKEN_ENDPOINT,
      clientId: "atrium-console",
      code: "authorization-code",
      codeVerifier: VERIFIER,
      redirectUri: "https://app.example.com/callback",
    });

    expect(tokens.access_token).toBe(ACCESS_TOKEN);
    expect(tokens.token_type).toBe("Bearer");
    expect(tokens.expires_in).toBe(300);
    expect(tokens.refresh_token).toBe("refresh-token");

    const request = requests[0]!;
    expect(request.url).toBe(TOKEN_ENDPOINT);
    expect(request.url).not.toContain(ACCESS_TOKEN);
    expect(request.init.method).toBe("POST");
    expect(requestHeader(request.init, "Content-Type")).toBe(
      "application/x-www-form-urlencoded",
    );
    const body = new URLSearchParams(responseBody(request.init));
    expect(body.get("grant_type")).toBe("authorization_code");
    expect(body.get("code")).toBe("authorization-code");
    expect(body.get("code_verifier")).toBe(VERIFIER);
    expect(body.get("client_id")).toBe("atrium-console");
    expect(body.get("redirect_uri")).toBe(
      "https://app.example.com/callback",
    );
    expect(body.has("client_secret")).toBe(false);
  });

  it("refreshes with a rotating refresh token", async () => {
    const { fetch, requests } = recordingFetch(() =>
      jsonResponse({
        access_token: "new-access",
        token_type: "Bearer",
        refresh_token: "new-refresh",
      }),
    );

    const tokens = await refreshAccessToken({
      fetch,
      tokenEndpoint: TOKEN_ENDPOINT,
      clientId: "atrium-console",
      refreshToken: "old-refresh",
    });

    expect(tokens.refresh_token).toBe("new-refresh");
    const body = new URLSearchParams(responseBody(requests[0]!.init));
    expect(body.get("grant_type")).toBe("refresh_token");
    expect(body.get("refresh_token")).toBe("old-refresh");
    expect(body.has("client_secret")).toBe(false);
  });

  it("surfaces OAuth error responses without leaking secrets", async () => {
    const { fetch } = recordingFetch(() =>
      jsonResponse(
        {
          error: "invalid_grant",
          error_description: "authorization code expired",
        },
        400,
      ),
    );

    const error = await exchangeAuthorizationCode({
      fetch,
      tokenEndpoint: TOKEN_ENDPOINT,
      clientId: "atrium-console",
      code: "expired",
      codeVerifier: VERIFIER,
    }).catch((caught: unknown) => caught);

    expect(error).toBeInstanceOf(AtriumOidcError);
    const oidcError = error as AtriumOidcError;
    expect(oidcError.code).toBe("invalid_grant");
    expect(oidcError.status).toBe(400);
    expect(oidcError.message).toBe("authorization code expired");
  });
});

describe("discovery and UserInfo", () => {
  it("fetches discovery and exposes typed endpoints", async () => {
    const { fetch, requests } = recordingFetch(() =>
      jsonResponse({
        issuer: "https://identity.example.com",
        authorization_endpoint:
          "https://identity.example.com/authorize",
        token_endpoint: TOKEN_ENDPOINT,
        userinfo_endpoint: "https://identity.example.com/userinfo",
        jwks_uri: "https://identity.example.com/jwks.json",
        code_challenge_methods_supported: ["S256"],
        scopes_supported: ["openid", "profile", "email"],
        claims_supported: ["sub", "platform_id", "tenant_id"],
      }),
    );

    const discovery = await fetchOidcDiscovery(
      fetch,
      "https://identity.example.com/",
    );

    expect(requests[0]!.url).toBe(
      "https://identity.example.com/.well-known/openid-configuration",
    );
    expect(discovery.token_endpoint).toBe(TOKEN_ENDPOINT);
    expect(discovery.code_challenge_methods_supported).toEqual(["S256"]);
    expect(discovery.claims_supported).toContain("platform_id");
  });

  it("rejects discovery without S256 support", async () => {
    const { fetch } = recordingFetch(() =>
      jsonResponse({
        issuer: "https://identity.example.com",
        authorization_endpoint:
          "https://identity.example.com/authorize",
        token_endpoint: TOKEN_ENDPOINT,
        userinfo_endpoint: "https://identity.example.com/userinfo",
        code_challenge_methods_supported: ["plain"],
      }),
    );

    await expect(
      fetchOidcDiscovery(fetch, "https://identity.example.com"),
    ).rejects.toMatchObject({ code: "pkce_not_supported" });
  });

  it("fetches UserInfo with Bearer auth and parses platform_id", async () => {
    const { fetch, requests } = recordingFetch(() =>
      jsonResponse({
        sub: "33333333-3333-4333-8333-333333333333",
        platform_id: "11111111-1111-4111-8111-111111111111",
        tenant_id: "22222222-2222-4222-8222-222222222222",
        email: "alice@example.com",
        email_verified: true,
        preferred_username: "alice",
      }),
    );

    const userInfo = await fetchUserInfo(
      fetch,
      "https://identity.example.com/userinfo",
      ACCESS_TOKEN,
    );

    expect(userInfo.platform_id).toBe(
      "11111111-1111-4111-8111-111111111111",
    );
    expect(userInfo.sub).toBe("33333333-3333-4333-8333-333333333333");
    expect(userInfo.email_verified).toBe(true);
    const request = requests[0]!;
    expect(request.url).toBe("https://identity.example.com/userinfo");
    expect(request.url).not.toContain(ACCESS_TOKEN);
    expect(requestHeader(request.init, "Authorization")).toBe(
      `Bearer ${ACCESS_TOKEN}`,
    );
  });

  it("requires sub and tolerates a missing platform_id for legacy tokens", () => {
    expect(() => parseUserInfo({ email: "alice@example.com" })).toThrow(
      AtriumOidcError,
    );
    expect(parseUserInfo({ sub: "user-1" }).platform_id).toBeUndefined();
  });
});

describe("ID token parsing", () => {
  it("decodes claims including platform_id without verifying", () => {
    const token = [
      base64UrlEncode(JSON.stringify({ alg: "RS256", typ: "JWT" })),
      base64UrlEncode(
        JSON.stringify({
          iss: "https://identity.example.com",
          sub: "tenant-user",
          aud: "atrium-console",
          exp: 1893456000,
          iat: 1893452400,
          nonce: "nonce-456",
          tenant_id: "tenant-1",
          platform_id: "platform-1",
          email: "alice@example.com",
        }),
      ),
      "signature",
    ].join(".");

    const claims = decodeIdTokenClaims(token);

    expect(claims.iss).toBe("https://identity.example.com");
    expect(claims.sub).toBe("tenant-user");
    expect(claims.platform_id).toBe("platform-1");
    expect(claims.tenant_id).toBe("tenant-1");
    expect(claims.nonce).toBe("nonce-456");
  });

  it("accepts aud arrays and rejects malformed tokens", () => {
    const token = [
      base64UrlEncode(JSON.stringify({ alg: "RS256" })),
      base64UrlEncode(
        JSON.stringify({
          iss: "https://identity.example.com",
          sub: "tenant-user",
          aud: ["atrium-console", "atrium-admin"],
          exp: 1893456000,
        }),
      ),
      "signature",
    ].join(".");

    expect(decodeIdTokenClaims(token).aud).toEqual([
      "atrium-console",
      "atrium-admin",
    ]);
    expect(() => decodeIdTokenClaims("not-a-jwt")).toThrow(AtriumOidcError);
  });
});
