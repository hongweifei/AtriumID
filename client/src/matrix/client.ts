import { createClient, IndexedDBStore, type MatrixClient, type SSOFlow } from "matrix-js-sdk";
import type { ClientConfig } from "../config";
import { AuthFlowError } from "../errors";
import { CRYPTO_DATABASE_PREFIX, SessionVault, type StoredSession } from "./session";
import { REFRESH_WINDOW_MS, refreshStoredSession, shouldRefreshSession } from "./tokens";

const SYNC_DATABASE_NAME = "atrium-client-sync";

export function ssoRedirectUrl(client: MatrixClient, redirectUrl: string, idpId?: string): string {
    return client.getSsoLoginUrl(redirectUrl, "sso", idpId);
}

export async function resolveSsoLoginUrl(config: ClientConfig, redirectUrl: string): Promise<string> {
    const client = createClient({ baseUrl: config.homeserverUrl });
    const flows = await client.loginFlows();
    const ssoFlow = flows.flows.find((flow): flow is SSOFlow => flow.type === "m.login.sso");
    if (ssoFlow === undefined) throw new AuthFlowError("auth.ssoUnavailable");
    const providers = ssoFlow.identity_providers ?? [];
    const idpId = providers.length === 1 ? providers[0]?.id : undefined;
    return ssoRedirectUrl(client, redirectUrl, idpId);
}

export async function completeTokenLogin(
    config: ClientConfig,
    token: string,
    vault: SessionVault,
    onAccessToken?: (token: string) => void,
): Promise<MatrixClient> {
    const client = createClient({ baseUrl: config.homeserverUrl });
    try {
        const response = await client.loginRequest({
            type: "m.login.token",
            token,
            refresh_token: true,
            initial_device_display_name: config.brandName,
        });
        const session: StoredSession = {
            userId: response.user_id,
            deviceId: response.device_id,
            accessToken: response.access_token,
            ...(response.refresh_token === undefined ? {} : { refreshToken: response.refresh_token }),
            ...(response.expires_in_ms === undefined ? {} : { expiresAt: Date.now() + response.expires_in_ms }),
        };
        vault.save(session);
        return await startSessionClient(config, session, vault, onAccessToken);
    } finally {
        client.stopClient();
    }
}

export async function startSessionClient(
    config: ClientConfig,
    session: StoredSession,
    vault: SessionVault,
    onAccessToken?: (token: string) => void,
): Promise<MatrixClient> {
    let activeSession = session;
    if (shouldRefreshSession(activeSession)) {
        try {
            activeSession = await refreshStoredSession(config, activeSession);
            vault.save(activeSession);
        } catch (error) {
            vault.clear();
            throw error;
        }
    }
    const store = new IndexedDBStore({
        indexedDB: window.indexedDB,
        localStorage: window.localStorage,
        dbName: SYNC_DATABASE_NAME,
    });
    const client = createClient({
        baseUrl: config.homeserverUrl,
        userId: activeSession.userId,
        deviceId: activeSession.deviceId,
        accessToken: activeSession.accessToken,
        store,
        timelineSupport: true,
    });
    try {
        await store.startup();
        await client.initRustCrypto({
            useIndexedDB: true,
            cryptoDatabasePrefix: CRYPTO_DATABASE_PREFIX,
        });
        const crypto = client.getCrypto();
        if (crypto !== undefined) crypto.globalBlacklistUnverifiedDevices = true;
        await client.startClient({
            initialSyncLimit: 40,
            lazyLoadMembers: true,
            resolveInvitesToProfiles: true,
        });
        onAccessToken?.(activeSession.accessToken);
        refreshDisposers.set(client, scheduleRuntimeRefresh(client, config, activeSession, vault, onAccessToken));
        return client;
    } catch (error) {
        client.stopClient();
        throw error;
    }
}

const refreshDisposers = new WeakMap<MatrixClient, () => void>();

export function disposeSessionRefresh(client: MatrixClient): void {
    refreshDisposers.get(client)?.();
    refreshDisposers.delete(client);
}

export function stopSessionClient(client: MatrixClient): void {
    disposeSessionRefresh(client);
    client.stopClient();
}

function scheduleRuntimeRefresh(
    client: MatrixClient,
    config: ClientConfig,
    session: StoredSession,
    vault: SessionVault,
    onAccessToken?: (token: string) => void,
): () => void {
    if (session.refreshToken === undefined || session.expiresAt === undefined) return () => undefined;
    let timer = 0;

    const arm = (expiresAt: number): void => {
        const delay = Math.max(1_000, expiresAt - Date.now() - REFRESH_WINDOW_MS);
        timer = window.setTimeout(() => {
            void attempt(expiresAt);
        }, delay);
    };

    const attempt = async (expiresAt: number): Promise<void> => {
        if (!client.clientRunning) return;
        const current = vault.load();
        if (current === null || current.refreshToken === undefined) return;
        try {
            const refreshed = await refreshStoredSession(config, current);
            if (!client.clientRunning) return;
            vault.save(refreshed);
            client.setAccessToken(refreshed.accessToken);
            onAccessToken?.(refreshed.accessToken);
            if (refreshed.expiresAt !== undefined) arm(refreshed.expiresAt);
        } catch {
            if (!client.clientRunning) return;
            const remaining = expiresAt - Date.now();
            if (remaining > 5_000) {
                timer = window.setTimeout(() => {
                    void attempt(expiresAt);
                }, Math.min(15_000, remaining - 5_000));
            }
        }
    };

    arm(session.expiresAt);
    return () => window.clearTimeout(timer);
}
