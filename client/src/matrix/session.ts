import type { KeyValueStore } from "../storage";

export const SESSION_STORAGE_KEY = "atrium.client.session.v1";
export const CRYPTO_DATABASE_PREFIX = "atrium-client-crypto";

export interface StoredSession {
    userId: string;
    deviceId: string;
    accessToken: string;
    refreshToken?: string;
    expiresAt?: number;
}

function parseSession(text: string): StoredSession | null {
    let parsed: unknown;
    try {
        parsed = JSON.parse(text);
    } catch {
        return null;
    }
    if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) return null;
    const source = parsed as Record<string, unknown>;
    const { userId, deviceId, accessToken, refreshToken, expiresAt } = source;
    if (typeof userId !== "string" || userId.length === 0) return null;
    if (typeof deviceId !== "string" || deviceId.length === 0) return null;
    if (typeof accessToken !== "string" || accessToken.length === 0) return null;
    if (refreshToken !== undefined && typeof refreshToken !== "string") return null;
    if (expiresAt !== undefined && typeof expiresAt !== "number") return null;
    return {
        userId,
        deviceId,
        accessToken,
        ...(refreshToken === undefined ? {} : { refreshToken }),
        ...(expiresAt === undefined ? {} : { expiresAt }),
    };
}

export class SessionVault {
    public constructor(private readonly store: KeyValueStore) {}

    public load(): StoredSession | null {
        const text = this.store.get(SESSION_STORAGE_KEY);
        if (text === null) return null;
        const session = parseSession(text);
        if (session === null) this.clear();
        return session;
    }

    public save(session: StoredSession): void {
        this.store.set(SESSION_STORAGE_KEY, JSON.stringify(session));
    }

    public clear(): void {
        this.store.remove(SESSION_STORAGE_KEY);
    }
}

export interface SessionClient {
    stopClient(): void;
    logout(stopClient?: boolean): Promise<unknown>;
    clearStores(args?: { cryptoDatabasePrefix?: string }): Promise<void>;
}

export interface LogoutOutcome {
    remoteFailed: boolean;
}

export async function logoutClient(client: SessionClient, vault: SessionVault): Promise<LogoutOutcome> {
    let remoteFailed = false;
    try {
        await client.logout(true);
    } catch {
        remoteFailed = true;
    }
    try {
        await client.clearStores({ cryptoDatabasePrefix: CRYPTO_DATABASE_PREFIX });
    } catch {
        remoteFailed = true;
    }
    vault.clear();
    try {
        client.stopClient();
    } catch {
        remoteFailed = true;
    }
    return { remoteFailed };
}
