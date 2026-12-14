import type { MatrixClient } from "matrix-js-sdk";
import "./styles.css";
import { deploymentBaseUrl } from "./base";
import { ConfigError, readWindowConfig, type ClientConfig } from "./config";
import { AuthFlowError, errorMessageKey } from "./errors";
import { Translator, type Locale } from "./i18n";
import {
    completeTokenLogin,
    disposeSessionRefresh,
    resolveSsoLoginUrl,
    startSessionClient,
    stopSessionClient,
} from "./matrix/client";
import { logoutClient, SessionVault } from "./matrix/session";
import { MediaProxyBridge } from "./media-proxy";
import { browserStore, type KeyValueStore } from "./storage";
import { ChatApp } from "./ui/app";
import { renderAuthScreen, renderConfigError, renderFatalScreen, renderSplash } from "./ui/auth";
import { applyBranding } from "./ui/branding";

const rootElement = document.querySelector<HTMLDivElement>("#app");
if (rootElement === null) throw new Error("missing #app root");
const root: HTMLDivElement = rootElement;

const STORAGE_PROBE = "atrium.client.probe";

interface Runtime {
    store: KeyValueStore;
    translator: Translator;
}

function createRuntime(): Runtime | null {
    const fallback = new Translator(
        {
            get: () => null,
            set: () => {
                throw new Error("storage unavailable");
            },
            remove: () => undefined,
        },
        navigator.language,
    );
    try {
        const store = browserStore();
        store.set(STORAGE_PROBE, "1");
        if (store.get(STORAGE_PROBE) !== "1") throw new Error("localStorage unavailable");
        store.remove(STORAGE_PROBE);
        return { store, translator: new Translator(store, navigator.language) };
    } catch {
        document.documentElement.lang = fallback.locale;
        renderFatalScreen(root, fallback.t("storage.title"), fallback.t("error.storage"));
        return null;
    }
}

const runtime = createRuntime();

if (runtime !== null) {
    const { store, translator } = runtime;
    const vault = new SessionVault(store);
    let config: ClientConfig | null = null;
    let activeClient: MatrixClient | null = null;
    let activeApp: ChatApp | null = null;
    let mediaProxy: MediaProxyBridge | null = null;
    let expiring = false;

    document.documentElement.lang = translator.locale;

    interface AuthState {
        busy: boolean;
        busyLabel: string;
        error: string | null;
        status: string | null;
    }

    let authState: AuthState = { busy: false, busyLabel: "", error: null, status: null };

    function setLocale(locale: Locale): void {
        translator.setLocale(locale);
        document.documentElement.lang = locale;
    }

    function teardown(): void {
        if (mediaProxy !== null) {
            mediaProxy.clear();
            mediaProxy = null;
        }
        if (activeApp !== null) {
            activeApp.destroy();
            activeApp = null;
        }
        if (activeClient !== null) {
            stopSessionClient(activeClient);
            activeClient = null;
        }
    }

    function paintAuth(): void {
        if (config === null) return;
        renderAuthScreen(
            root,
            config,
            translator,
            {
                busy: authState.busy,
                busyLabel: authState.busyLabel.length === 0 ? translator.t("auth.signingIn") : authState.busyLabel,
                error: authState.error,
                status: authState.status,
            },
            {
                onSignIn: () => {
                    void beginSignIn();
                },
                onLocaleChange: (locale) => {
                    setLocale(locale);
                    paintAuth();
                },
            },
        );
    }

    function showAuth(next: Partial<AuthState> = {}): void {
        teardown();
        authState = { busy: false, busyLabel: "", error: null, status: null, ...next };
        paintAuth();
    }

    function describeAuthError(error: unknown): string {
        if (error instanceof AuthFlowError) return translator.t(error.messageKey);
        return translator.t(errorMessageKey(error));
    }

    async function beginSignIn(): Promise<void> {
        if (config === null) return;
        const clientConfig = config;
        authState = { busy: true, busyLabel: translator.t("auth.signingIn"), error: null, status: translator.t("auth.signingIn") };
        paintAuth();
        try {
            const redirectUrl = deploymentBaseUrl(document.baseURI);
            const url = await resolveSsoLoginUrl(clientConfig, redirectUrl);
            window.location.assign(url);
        } catch (error) {
            authState = {
                busy: false,
                busyLabel: "",
                error: describeAuthError(error),
                status: null,
            };
            paintAuth();
        }
    }

    function readLoginToken(): string | null {
        return new URL(window.location.href).searchParams.get("loginToken");
    }

    function stripLoginToken(): void {
        const url = new URL(window.location.href);
        url.searchParams.delete("loginToken");
        window.history.replaceState(null, "", `${url.pathname}${url.search}${url.hash}`);
    }

    function launch(client: MatrixClient): void {
        if (config === null) return;
        activeClient = client;
        mediaProxy = new MediaProxyBridge(config.homeserverUrl);
        const app = new ChatApp(root, client, config, translator, vault, mediaProxy, {
            onSignedOut: (remoteFailed: boolean) => {
                showAuth(
                    remoteFailed
                        ? { error: translator.t("error.logout") }
                        : { status: translator.t("auth.loggedOut") },
                );
            },
            onSessionExpired: () => {
                void expireSession();
            },
        });
        activeApp = app;
        app.mount();
        const proxy = mediaProxy;
        void proxy.start(client.getAccessToken()).then((ready) => {
            if (ready && activeApp === app) app.refreshMediaPlayback();
        });
    }

    async function expireSession(): Promise<void> {
        if (expiring) return;
        expiring = true;
        try {
            const client = activeClient;
            activeApp?.destroy();
            activeApp = null;
            if (client !== null) {
                disposeSessionRefresh(client);
                await logoutClient(client, vault);
            } else {
                vault.clear();
            }
            activeClient = null;
            showAuth({ error: translator.t("auth.sessionExpired") });
        } finally {
            expiring = false;
        }
    }

    async function boot(): Promise<void> {
        let clientConfig: ClientConfig;
        try {
            clientConfig = readWindowConfig(window.ATRIUM_CLIENT_CONFIG, window.location.origin);
            config = clientConfig;
        } catch (error) {
            if (!(error instanceof ConfigError)) throw error;
            const configError = error;
            const paint = (): void => {
                renderConfigError(root, translator, configError, (locale) => {
                    setLocale(locale);
                    paint();
                });
            };
            document.documentElement.lang = translator.locale;
            paint();
            return;
        }

        applyBranding(clientConfig);
        document.documentElement.lang = translator.locale;

        const loginToken = readLoginToken();
        if (loginToken !== null) {
            stripLoginToken();
            renderSplash(root, translator.t("auth.completing"), clientConfig.brandName);
            try {
                const client = await completeTokenLogin(clientConfig, loginToken, vault, (token) => {
                    mediaProxy?.setToken(token);
                });
                launch(client);
            } catch (error) {
                vault.clear();
                showAuth({ error: describeAuthError(error) });
            }
            return;
        }

        const stored = vault.load();
        if (stored === null) {
            showAuth();
            return;
        }
        renderSplash(root, translator.t("auth.restoring"), clientConfig.brandName);
        try {
            const client = await startSessionClient(clientConfig, stored, vault, (token) => {
                mediaProxy?.setToken(token);
            });
            launch(client);
        } catch (error) {
            vault.clear();
            showAuth({ error: translator.t(errorMessageKey(error)) });
        }
    }

    void boot();
}
