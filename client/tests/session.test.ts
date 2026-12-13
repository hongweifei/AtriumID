import { describe, expect, it, vi } from "vitest";
import {
    CRYPTO_DATABASE_PREFIX,
    logoutClient,
    SESSION_STORAGE_KEY,
    SessionVault,
    type SessionClient,
    type StoredSession,
} from "../src/matrix/session";
import { shouldRefreshSession } from "../src/matrix/tokens";
import type { KeyValueStore } from "../src/storage";

class MemoryStore implements KeyValueStore {
    public readonly values = new Map<string, string>();

    public get(key: string): string | null {
        return this.values.get(key) ?? null;
    }

    public set(key: string, value: string): void {
        this.values.set(key, value);
    }

    public remove(key: string): void {
        this.values.delete(key);
    }
}

const SESSION: StoredSession = {
    userId: "@alice:example.com",
    deviceId: "DEVICE",
    accessToken: "access-token",
    refreshToken: "refresh-token",
    expiresAt: 1_800_000_000_000,
};

describe("SessionVault", () => {
    it("round-trips a session and clears it on logout", () => {
        const store = new MemoryStore();
        const vault = new SessionVault(store);
        vault.save(SESSION);
        expect(vault.load()).toEqual(SESSION);
        vault.clear();
        expect(vault.load()).toBeNull();
        expect(store.values.has(SESSION_STORAGE_KEY)).toBe(false);
    });

    it("discards tampered or incomplete stored state", () => {
        const store = new MemoryStore();
        const vault = new SessionVault(store);
        store.set(SESSION_STORAGE_KEY, "{broken json");
        expect(vault.load()).toBeNull();
        expect(store.values.has(SESSION_STORAGE_KEY)).toBe(false);

        store.set(SESSION_STORAGE_KEY, JSON.stringify({ userId: "@alice:example.com" }));
        expect(vault.load()).toBeNull();
        expect(store.values.has(SESSION_STORAGE_KEY)).toBe(false);
    });
});

describe("logoutClient", () => {
    function fakeClient(overrides: Partial<SessionClient> = {}): SessionClient {
        return {
            stopClient: vi.fn(),
            logout: vi.fn().mockResolvedValue({}),
            clearStores: vi.fn().mockResolvedValue(undefined),
            ...overrides,
        };
    }

    it("logs out remotely first, then clears crypto and session state, then stops", async () => {
        const vault = new SessionVault(new MemoryStore());
        vault.save(SESSION);
        const order: string[] = [];
        const client = fakeClient({
            logout: vi.fn().mockImplementation(async () => {
                order.push("logout");
            }),
            clearStores: vi.fn().mockImplementation(async () => {
                order.push("clearStores");
            }),
            stopClient: vi.fn().mockImplementation(() => {
                order.push("stopClient");
            }),
        });

        const outcome = await logoutClient(client, vault);

        expect(outcome.remoteFailed).toBe(false);
        expect(vault.load()).toBeNull();
        expect(client.logout).toHaveBeenCalledWith(true);
        expect(client.clearStores).toHaveBeenCalledWith({ cryptoDatabasePrefix: CRYPTO_DATABASE_PREFIX });
        expect(order).toEqual(["logout", "clearStores", "stopClient"]);
    });

    it("still clears all local state when server logout and store clearing fail", async () => {
        const vault = new SessionVault(new MemoryStore());
        vault.save(SESSION);
        const client = fakeClient({
            logout: vi.fn().mockRejectedValue(new Error("network")),
            clearStores: vi.fn().mockRejectedValue(new Error("indexeddb")),
        });

        const outcome = await logoutClient(client, vault);

        expect(outcome.remoteFailed).toBe(true);
        expect(vault.load()).toBeNull();
    });
});

describe("session refresh timing", () => {
    it("refreshes only when the token is close to expiring and a refresh token exists", () => {
        const now = 1_000_000;
        const withRefresh: StoredSession = { ...SESSION, expiresAt: now + 30_000 };
        expect(shouldRefreshSession(withRefresh, now)).toBe(true);
        expect(shouldRefreshSession({ ...withRefresh, expiresAt: now + 5 * 60_000 }, now)).toBe(false);
        const { refreshToken: _refreshToken, ...withoutRefresh } = SESSION;
        expect(shouldRefreshSession(withoutRefresh, now)).toBe(false);
    });
});
