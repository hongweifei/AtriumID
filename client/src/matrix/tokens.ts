import { createClient } from "matrix-js-sdk";
import type { ClientConfig } from "../config";
import { AuthFlowError } from "../errors";
import type { StoredSession } from "./session";

export const REFRESH_WINDOW_MS = 60_000;

export function shouldRefreshSession(session: StoredSession, nowMs = Date.now()): boolean {
    if (session.refreshToken === undefined || session.expiresAt === undefined) return false;
    return session.expiresAt - nowMs <= REFRESH_WINDOW_MS;
}

export async function refreshStoredSession(config: ClientConfig, session: StoredSession): Promise<StoredSession> {
    if (session.refreshToken === undefined) throw new AuthFlowError("auth.sessionExpired");
    const client = createClient({ baseUrl: config.homeserverUrl });
    try {
        const response = await client.refreshToken(session.refreshToken);
        return {
            ...session,
            accessToken: response.access_token,
            refreshToken: response.refresh_token,
            expiresAt: Date.now() + response.expires_in_ms,
        };
    } catch {
        throw new AuthFlowError("auth.sessionExpired");
    } finally {
        client.stopClient();
    }
}
