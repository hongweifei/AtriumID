import type { FetchLike } from "./client.js";

/** OIDC helper failures. Messages never include tokens or client secrets. */
export class AtriumOidcError extends Error {
  override readonly name = "AtriumOidcError";
  readonly code: string;
  readonly status: number | undefined;

  constructor(code: string, message: string, status?: number) {
    super(message);
    this.code = code;
    this.status = status;
  }
}

export interface OidcDiscoveryDocument {
  issuer: string;
  authorization_endpoint: string;
  token_endpoint: string;
  userinfo_endpoint: string;
  jwks_uri?: string;
  end_session_endpoint?: string;
  code_challenge_methods_supported?: string[];
  scopes_supported?: string[];
  claims_supported?: string[];
}

export interface OidcTokenResponse {
  access_token: string;
  token_type: string;
  expires_in?: number;
  refresh_token?: string;
  id_token?: string;
  scope?: string;
}

/**
 * Claims returned by `/userinfo`. `sub` stays the tenant user ID; `platform_id`
 * is the person-level identifier shared across tenants. Tokens issued before
 * the platform identity rollout may omit `platform_id`.
 */
export interface AtriumUserInfo {
  sub: string;
  platform_id?: string;
  tenant_id?: string;
  name?: string;
  preferred_username?: string;
  email?: string;
  email_verified?: boolean;
}

/**
 * A decoded ID token payload. This is parsing only: callers MUST verify the
 * signature, issuer, audience, expiry, and nonce before trusting any claim.
 */
export interface AtriumIdTokenClaims {
  iss: string;
  sub: string;
  aud: string | string[];
  exp: number;
  iat?: number;
  nonce?: string;
  tenant_id?: string;
  platform_id?: string;
  name?: string;
  preferred_username?: string;
  email?: string;
  email_verified?: boolean;
}

export interface PkcePair {
  verifier: string;
  challenge: string;
  method: "S256";
}

export type RandomBytes = (size: number) => Uint8Array;

export interface AuthorizationUrlOptions {
  authorizationEndpoint: string;
  clientId: string;
  redirectUri: string;
  codeChallenge: string;
  state?: string;
  nonce?: string;
  /** Defaults to `openid profile email`. */
  scopes?: string[];
  prompt?: string;
  loginHint?: string;
  /** Additional non-reserved query parameters. */
  extraParams?: Readonly<Record<string, string>>;
}

export interface CodeExchangeOptions {
  fetch: FetchLike;
  tokenEndpoint: string;
  clientId: string;
  code: string;
  codeVerifier: string;
  redirectUri?: string;
}

export interface RefreshTokenOptions {
  fetch: FetchLike;
  tokenEndpoint: string;
  clientId: string;
  refreshToken: string;
  scope?: string;
}

const PKCE_VERIFIER_PATTERN = /^[A-Za-z0-9\-._~]{43,128}$/;
const PKCE_CHALLENGE_PATTERN = /^[A-Za-z0-9_-]{43}$/;
const RESERVED_AUTHORIZATION_PARAMS: Readonly<Record<string, true>> = {
  response_type: true,
  client_id: true,
  redirect_uri: true,
  code_challenge: true,
  code_challenge_method: true,
  scope: true,
  state: true,
  nonce: true,
  client_secret: true,
  code_verifier: true,
  grant_type: true,
  username: true,
  password: true,
};

function asRecord(value: unknown): Record<string, unknown> | undefined {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    return undefined;
  }
  return value as Record<string, unknown>;
}

function readString(
  record: Record<string, unknown>,
  key: string,
): string | undefined {
  const value = record[key];
  return typeof value === "string" ? value : undefined;
}

function requireString(record: Record<string, unknown>, key: string): string {
  const value = readString(record, key);
  if (value === undefined || value === "") {
    throw new AtriumOidcError(
      "invalid_response",
      `OIDC response is missing the ${key} field`,
    );
  }
  return value;
}

function defaultRandomBytes(size: number): Uint8Array {
  const cryptoApi = globalThis.crypto;
  if (
    cryptoApi === undefined ||
    typeof cryptoApi.getRandomValues !== "function"
  ) {
    throw new AtriumOidcError(
      "crypto_unavailable",
      "Web Crypto getRandomValues is required to generate a PKCE verifier",
    );
  }
  return cryptoApi.getRandomValues(new Uint8Array(size));
}

function bytesToBase64Url(bytes: Uint8Array): string {
  let binary = "";
  for (const byte of bytes) {
    binary += String.fromCharCode(byte);
  }
  return btoa(binary)
    .replace(/\+/g, "-")
    .replace(/\//g, "_")
    .replace(/=+$/, "");
}

function base64UrlToBytes(value: string): Uint8Array {
  const normalized = value.replace(/-/g, "+").replace(/_/g, "/");
  const padded = normalized.padEnd(
    normalized.length + ((4 - (normalized.length % 4)) % 4),
    "=",
  );
  const binary = atob(padded);
  const bytes = new Uint8Array(binary.length);
  for (let index = 0; index < binary.length; index += 1) {
    bytes[index] = binary.charCodeAt(index);
  }
  return bytes;
}

function parseJsonObject(text: string, context: string): Record<string, unknown> {
  let raw: unknown;
  try {
    raw = JSON.parse(text);
  } catch (cause) {
    throw new AtriumOidcError("invalid_json", `${context} is not valid JSON`);
  }
  const record = asRecord(raw);
  if (record === undefined) {
    throw new AtriumOidcError("invalid_json", `${context} is not a JSON object`);
  }
  return record;
}

/** Validates a PKCE verifier created elsewhere. */
export function assertPkceVerifier(verifier: string): void {
  if (!PKCE_VERIFIER_PATTERN.test(verifier)) {
    throw new AtriumOidcError(
      "invalid_pkce_verifier",
      "PKCE verifier must be 43-128 characters of [A-Za-z0-9-._~]",
    );
  }
}

/** Creates a 43-character base64url PKCE verifier from 32 random bytes. */
export function createPkceVerifier(
  randomBytes: RandomBytes = defaultRandomBytes,
): string {
  const verifier = bytesToBase64Url(randomBytes(32));
  assertPkceVerifier(verifier);
  return verifier;
}

/** Computes the RFC 7636 S256 code challenge. */
export async function createPkceChallenge(verifier: string): Promise<string> {
  assertPkceVerifier(verifier);
  const subtle = globalThis.crypto?.subtle;
  if (subtle === undefined) {
    throw new AtriumOidcError(
      "crypto_unavailable",
      "Web Crypto subtle.digest is required for PKCE S256",
    );
  }
  const digest = await subtle.digest(
    "SHA-256",
    new TextEncoder().encode(verifier),
  );
  return bytesToBase64Url(new Uint8Array(digest));
}

export async function createPkcePair(
  randomBytes: RandomBytes = defaultRandomBytes,
): Promise<PkcePair> {
  const verifier = createPkceVerifier(randomBytes);
  return {
    verifier,
    challenge: await createPkceChallenge(verifier),
    method: "S256",
  };
}

/**
 * Fetches and validates the tenant OIDC discovery document. The PKCE S256
 * method must be offered when the server advertises challenge methods.
 */
export async function fetchOidcDiscovery(
  fetchImpl: FetchLike,
  issuer: string,
): Promise<OidcDiscoveryDocument> {
  const base = issuer.replace(/\/+$/, "");
  const url = `${base}/.well-known/openid-configuration`;
  let response: Response;
  try {
    response = await fetchImpl(url, {
      method: "GET",
      headers: { Accept: "application/json" },
    });
  } catch (cause) {
    throw new AtriumOidcError(
      "network_error",
      "Could not reach the OIDC discovery endpoint",
    );
  }
  if (!response.ok) {
    throw new AtriumOidcError(
      "discovery_failed",
      `OIDC discovery returned HTTP ${response.status}`,
      response.status,
    );
  }
  const record = parseJsonObject(await response.text(), "OIDC discovery");
  const document: OidcDiscoveryDocument = {
    issuer: requireString(record, "issuer"),
    authorization_endpoint: requireString(record, "authorization_endpoint"),
    token_endpoint: requireString(record, "token_endpoint"),
    userinfo_endpoint: requireString(record, "userinfo_endpoint"),
  };
  const jwksUri = readString(record, "jwks_uri");
  if (jwksUri !== undefined) {
    document.jwks_uri = jwksUri;
  }
  const endSession = readString(record, "end_session_endpoint");
  if (endSession !== undefined) {
    document.end_session_endpoint = endSession;
  }
  const methods = record["code_challenge_methods_supported"];
  if (Array.isArray(methods)) {
    const supported = methods.filter(
      (method): method is string => typeof method === "string",
    );
    document.code_challenge_methods_supported = supported;
    if (!supported.includes("S256")) {
      throw new AtriumOidcError(
        "pkce_not_supported",
        "OIDC provider does not advertise PKCE S256",
      );
    }
  } else if (methods !== undefined) {
    throw new AtriumOidcError(
      "invalid_response",
      "code_challenge_methods_supported must be an array",
    );
  }
  const scopes = record["scopes_supported"];
  if (Array.isArray(scopes)) {
    document.scopes_supported = scopes.filter(
      (scope): scope is string => typeof scope === "string",
    );
  }
  const claims = record["claims_supported"];
  if (Array.isArray(claims)) {
    document.claims_supported = claims.filter(
      (claim): claim is string => typeof claim === "string",
    );
  }
  return document;
}

/**
 * Builds an authorization-code + PKCE S256 URL. `client_secret` and other
 * reserved parameters are rejected so a secret can never leak into a URL.
 */
export function buildAuthorizationUrl(
  options: AuthorizationUrlOptions,
): string {
  if (!PKCE_CHALLENGE_PATTERN.test(options.codeChallenge)) {
    throw new AtriumOidcError(
      "invalid_pkce_challenge",
      "codeChallenge must be a 43-character base64url S256 challenge",
    );
  }
  const url = new URL(options.authorizationEndpoint);
  const params = url.searchParams;
  params.set("response_type", "code");
  params.set("client_id", options.clientId);
  params.set("redirect_uri", options.redirectUri);
  params.set("code_challenge", options.codeChallenge);
  params.set("code_challenge_method", "S256");
  params.set(
    "scope",
    (options.scopes ?? ["openid", "profile", "email"]).join(" "),
  );
  if (options.state !== undefined) {
    params.set("state", options.state);
  }
  if (options.nonce !== undefined) {
    params.set("nonce", options.nonce);
  }
  if (options.prompt !== undefined) {
    params.set("prompt", options.prompt);
  }
  if (options.loginHint !== undefined) {
    params.set("login_hint", options.loginHint);
  }
  for (const [key, value] of Object.entries(options.extraParams ?? {})) {
    if (Object.hasOwn(RESERVED_AUTHORIZATION_PARAMS, key.toLowerCase())) {
      throw new AtriumOidcError(
        "invalid_parameter",
        `Authorization parameter ${key} is reserved`,
      );
    }
    params.set(key, value);
  }
  return url.toString();
}

async function postTokenRequest(
  fetchImpl: FetchLike,
  tokenEndpoint: string,
  params: URLSearchParams,
): Promise<OidcTokenResponse> {
  let response: Response;
  try {
    response = await fetchImpl(tokenEndpoint, {
      method: "POST",
      headers: {
        Accept: "application/json",
        "Content-Type": "application/x-www-form-urlencoded",
      },
      body: params.toString(),
    });
  } catch (cause) {
    throw new AtriumOidcError(
      "network_error",
      "Could not reach the OIDC token endpoint",
    );
  }
  if (!response.ok) {
    let code = "token_request_failed";
    let description = `OIDC token endpoint returned HTTP ${response.status}`;
    try {
      const record = asRecord(await response.json());
      if (record !== undefined) {
        code = readString(record, "error") ?? code;
        description =
          readString(record, "error_description") ?? description;
      }
    } catch {
      // The status fallback above is enough for a non-JSON error body.
    }
    throw new AtriumOidcError(code, description, response.status);
  }
  return parseTokenResponse(
    parseJsonObject(await response.text(), "OIDC token response"),
  );
}

/** Validates a parsed OIDC token response. */
export function parseTokenResponse(raw: unknown): OidcTokenResponse {
  const record = asRecord(raw);
  if (record === undefined) {
    throw new AtriumOidcError(
      "invalid_response",
      "OIDC token response is not a JSON object",
    );
  }
  const token: OidcTokenResponse = {
    access_token: requireString(record, "access_token"),
    token_type: requireString(record, "token_type"),
  };
  const expiresIn = record["expires_in"];
  if (typeof expiresIn === "number" && Number.isFinite(expiresIn)) {
    token.expires_in = expiresIn;
  }
  const refreshToken = readString(record, "refresh_token");
  if (refreshToken !== undefined) {
    token.refresh_token = refreshToken;
  }
  const idToken = readString(record, "id_token");
  if (idToken !== undefined) {
    token.id_token = idToken;
  }
  const scope = readString(record, "scope");
  if (scope !== undefined) {
    token.scope = scope;
  }
  return token;
}

/** Exchanges an authorization code with PKCE. No client secret is sent. */
export async function exchangeAuthorizationCode(
  options: CodeExchangeOptions,
): Promise<OidcTokenResponse> {
  assertPkceVerifier(options.codeVerifier);
  const params = new URLSearchParams({
    grant_type: "authorization_code",
    code: options.code,
    client_id: options.clientId,
    code_verifier: options.codeVerifier,
  });
  if (options.redirectUri !== undefined) {
    params.set("redirect_uri", options.redirectUri);
  }
  return postTokenRequest(options.fetch, options.tokenEndpoint, params);
}

/** Refreshes tokens for a public client using the rotating refresh token. */
export async function refreshAccessToken(
  options: RefreshTokenOptions,
): Promise<OidcTokenResponse> {
  const params = new URLSearchParams({
    grant_type: "refresh_token",
    refresh_token: options.refreshToken,
    client_id: options.clientId,
  });
  if (options.scope !== undefined) {
    params.set("scope", options.scope);
  }
  return postTokenRequest(options.fetch, options.tokenEndpoint, params);
}

/** Parses `/userinfo` JSON into typed Atrium claims. */
export function parseUserInfo(raw: unknown): AtriumUserInfo {
  const record = asRecord(raw);
  if (record === undefined) {
    throw new AtriumOidcError(
      "invalid_response",
      "UserInfo response is not a JSON object",
    );
  }
  const userInfo: AtriumUserInfo = { sub: requireString(record, "sub") };
  const strings: ReadonlyArray<
    "platform_id" | "tenant_id" | "name" | "preferred_username" | "email"
  > = [
    "platform_id",
    "tenant_id",
    "name",
    "preferred_username",
    "email",
  ];
  for (const key of strings) {
    const value = readString(record, key);
    if (value !== undefined) {
      userInfo[key] = value;
    }
  }
  const emailVerified = record["email_verified"];
  if (typeof emailVerified === "boolean") {
    userInfo.email_verified = emailVerified;
  }
  return userInfo;
}

/** Fetches `/userinfo` with a Bearer token supplied by the caller. */
export async function fetchUserInfo(
  fetchImpl: FetchLike,
  userinfoEndpoint: string,
  accessToken: string,
): Promise<AtriumUserInfo> {
  let response: Response;
  try {
    response = await fetchImpl(userinfoEndpoint, {
      method: "GET",
      headers: {
        Accept: "application/json",
        Authorization: `Bearer ${accessToken}`,
      },
    });
  } catch (cause) {
    throw new AtriumOidcError(
      "network_error",
      "Could not reach the OIDC UserInfo endpoint",
    );
  }
  if (!response.ok) {
    throw new AtriumOidcError(
      "userinfo_failed",
      `OIDC UserInfo returned HTTP ${response.status}`,
      response.status,
    );
  }
  return parseUserInfo(
    parseJsonObject(await response.text(), "OIDC UserInfo"),
  );
}

/**
 * Decodes an ID token payload without verifying it. Use only after a verified
 * library has validated the signature, issuer, audience, expiry, and nonce.
 */
export function decodeIdTokenClaims(idToken: string): AtriumIdTokenClaims {
  const parts = idToken.split(".");
  const payload = parts[1];
  if (parts.length !== 3 || payload === undefined || payload === "") {
    throw new AtriumOidcError(
      "invalid_id_token",
      "ID token is not a three-part JWT",
    );
  }
  let record: Record<string, unknown>;
  try {
    const decoded = new TextDecoder().decode(base64UrlToBytes(payload));
    record = parseJsonObject(decoded, "ID token payload");
  } catch (cause) {
    if (cause instanceof AtriumOidcError) {
      throw cause;
    }
    throw new AtriumOidcError(
      "invalid_id_token",
      "ID token payload is not base64url JSON",
    );
  }
  const issuer = requireString(record, "iss");
  const subject = requireString(record, "sub");
  const audienceRaw = record["aud"];
  const audience =
    typeof audienceRaw === "string"
      ? audienceRaw
      : Array.isArray(audienceRaw)
        ? audienceRaw.filter(
            (value): value is string => typeof value === "string",
          )
        : undefined;
  if (
    audience === undefined ||
    (typeof audience === "string" && audience === "") ||
    (Array.isArray(audience) && audience.length === 0)
  ) {
    throw new AtriumOidcError(
      "invalid_response",
      "ID token is missing a valid aud claim",
    );
  }
  const expiry = record["exp"];
  if (typeof expiry !== "number" || !Number.isFinite(expiry)) {
    throw new AtriumOidcError(
      "invalid_response",
      "ID token is missing a numeric exp claim",
    );
  }
  const claims: AtriumIdTokenClaims = {
    iss: issuer,
    sub: subject,
    aud: audience,
    exp: expiry,
  };
  const issuedAt = record["iat"];
  if (typeof issuedAt === "number" && Number.isFinite(issuedAt)) {
    claims.iat = issuedAt;
  }
  const strings: ReadonlyArray<
    | "nonce"
    | "tenant_id"
    | "platform_id"
    | "name"
    | "preferred_username"
    | "email"
  > = [
    "nonce",
    "tenant_id",
    "platform_id",
    "name",
    "preferred_username",
    "email",
  ];
  for (const key of strings) {
    const value = readString(record, key);
    if (value !== undefined) {
      claims[key] = value;
    }
  }
  const emailVerified = record["email_verified"];
  if (typeof emailVerified === "boolean") {
    claims.email_verified = emailVerified;
  }
  return claims;
}
