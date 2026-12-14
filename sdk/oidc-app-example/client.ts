/**
 * Self-contained OIDC authorization-code + PKCE client for Atrium.
 *
 * This example has no dependencies and only needs the Web Crypto, Fetch and session
 * storage APIs available in modern browsers. It is documentation, not part of the
 * published SDK build; native apps should use their platform's secure storage.
 */

export interface OIDCConfiguration {
  issuer: string;
  clientId: string;
  redirectUri: string;
  postLogoutRedirectUri?: string;
  scopes?: string[];
  /** Only for confidential backends. Never ship a secret in a browser or app. */
  clientSecret?: string;
}

export interface TokenSet {
  access_token: string;
  token_type: string;
  expires_in: number;
  refresh_token?: string;
  id_token?: string;
  scope: string;
}

interface AuthorizationState {
  state: string;
  nonce: string;
  codeVerifier: string;
}

const stateKey = "atrium.oidc.state";

function base64url(bytes: Uint8Array): string {
  let binary = "";
  for (const byte of bytes) binary += String.fromCharCode(byte);
  return btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

function randomValue(): string {
  return base64url(crypto.getRandomValues(new Uint8Array(32)));
}

async function pkceChallenge(verifier: string): Promise<string> {
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(verifier));
  return base64url(new Uint8Array(digest));
}

export async function beginAuthorization(config: OIDCConfiguration): Promise<string> {
  const authorization = await fetch(`${config.issuer}/.well-known/openid-configuration`).then((response) => {
    if (!response.ok) throw new Error(`discovery failed: ${response.status}`);
    return response.json() as Promise<{ authorization_endpoint: string }>;
  });
  const state: AuthorizationState = { state: randomValue(), nonce: randomValue(), codeVerifier: randomValue() };
  sessionStorage.setItem(stateKey, JSON.stringify(state));
  const url = new URL(authorization.authorization_endpoint);
  url.searchParams.set("response_type", "code");
  url.searchParams.set("client_id", config.clientId);
  url.searchParams.set("redirect_uri", config.redirectUri);
  url.searchParams.set("scope", (config.scopes ?? ["openid", "profile", "email", "offline_access"]).join(" "));
  url.searchParams.set("state", state.state);
  url.searchParams.set("nonce", state.nonce);
  url.searchParams.set("code_challenge", await pkceChallenge(state.codeVerifier));
  url.searchParams.set("code_challenge_method", "S256");
  return url.toString();
}

export async function completeAuthorization(
  config: OIDCConfiguration,
  currentURL = window.location.href,
): Promise<TokenSet> {
  const params = new URL(currentURL).searchParams;
  const error = params.get("error");
  if (error) throw new Error(`authorization failed: ${error}`);
  const code = params.get("code");
  const returnedState = params.get("state");
  const stored = sessionStorage.getItem(stateKey);
  sessionStorage.removeItem(stateKey);
  if (!code || !stored) throw new Error("missing authorization code or state");
  const state = JSON.parse(stored) as AuthorizationState;
  if (returnedState !== state.state) throw new Error("state mismatch");

  const body = new URLSearchParams({
    grant_type: "authorization_code",
    client_id: config.clientId,
    code,
    redirect_uri: config.redirectUri,
    code_verifier: state.codeVerifier,
  });
  if (config.clientSecret) {
    // Confidential clients normally use HTTP Basic. Post authentication is shown
    // here to keep the example browser-compatible.
    body.set("client_secret", config.clientSecret);
  }
  const response = await fetch(`${config.issuer}/token`, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body,
  });
  if (!response.ok) throw new Error(`token exchange failed: ${response.status} ${await response.text()}`);
  return response.json() as Promise<TokenSet>;
}

/** Rotate the refresh token. Persist the returned refresh_token immediately. */
export async function refresh(config: OIDCConfiguration, refreshToken: string): Promise<TokenSet> {
  const body = new URLSearchParams({
    grant_type: "refresh_token",
    client_id: config.clientId,
    refresh_token: refreshToken,
  });
  if (config.clientSecret) body.set("client_secret", config.clientSecret);
  const response = await fetch(`${config.issuer}/token`, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body,
  });
  if (!response.ok) throw new Error(`refresh failed: ${response.status} ${await response.text()}`);
  return response.json() as Promise<TokenSet>;
}

export function logoutURL(config: OIDCConfiguration, idToken?: string): string {
  const url = new URL(`${config.issuer}/logout`);
  if (idToken) url.searchParams.set("id_token_hint", idToken);
  url.searchParams.set("client_id", config.clientId);
  if (config.postLogoutRedirectUri) url.searchParams.set("post_logout_redirect_uri", config.postLogoutRedirectUri);
  return url.toString();
}

/** Read app_roles from the access token payload without verifying it. Verify on the server. */
export function appRoles(accessToken: string): string[] {
  const payload = accessToken.split(".")[1];
  if (!payload) return [];
  const normalized = payload.replace(/-/g, "+").replace(/_/g, "/");
  const padded = normalized + "=".repeat((4 - (normalized.length % 4)) % 4);
  const json = JSON.parse(atob(padded));
  return Array.isArray(json.app_roles) ? json.app_roles : [];
}
