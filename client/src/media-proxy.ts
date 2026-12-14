import type { AttachmentKind } from "./security";
import { mediaProxyPath, serviceWorkerDeployment } from "./base";

export type MediaPlaybackMode = "proxy" | "blob";

const MXC_PATTERN = /^mxc:\/\/([A-Za-z0-9.-]+(?::[0-9]+)?)\/([A-Za-z0-9_-]+)$/;

export function isMxcMediaUrl(value: string): boolean {
    return MXC_PATTERN.test(value);
}

export function mediaProxySrc(baseUri: string, mxcUrl: string): string | null {
    if (!isMxcMediaUrl(mxcUrl)) return null;
    return `${mediaProxyPath(baseUri)}?url=${encodeURIComponent(mxcUrl)}`;
}

export function mediaPlaybackMode(kind: AttachmentKind, encrypted: boolean, proxyReady: boolean): MediaPlaybackMode {
    if (encrypted || !proxyReady) return "blob";
    return kind === "video" || kind === "audio" ? "proxy" : "blob";
}

export interface MediaProxyConfiguration {
    token: string | null;
    homeserverUrl: string;
}

export class MediaProxyBridge {
    private readonly homeserverUrl: string;
    private worker: ServiceWorker | null = null;
    private cachedToken: string | null = null;
    private ready = false;

    public constructor(homeserverUrl: string) {
        this.homeserverUrl = homeserverUrl;
    }

    public get isReady(): boolean {
        return this.ready;
    }

    public async start(token: string | null): Promise<boolean> {
        this.cachedToken = token;
        if (!("serviceWorker" in navigator)) return false;
        try {
            const deployment = serviceWorkerDeployment(document.baseURI);
            const registration = await navigator.serviceWorker.register(deployment.scriptUrl, {
                scope: deployment.scope,
                type: "module",
            });
            await navigator.serviceWorker.ready;
            if (navigator.serviceWorker.controller === null) {
                await new Promise<void>((resolve) => {
                    const timer = window.setTimeout(() => {
                        navigator.serviceWorker.removeEventListener("controllerchange", onChange);
                        resolve();
                    }, 2000);
                    const onChange = (): void => {
                        window.clearTimeout(timer);
                        resolve();
                    };
                    navigator.serviceWorker.addEventListener("controllerchange", onChange, { once: true });
                });
            }
            if (navigator.serviceWorker.controller === null) return false;
            const worker = registration.active;
            if (worker === null || worker.state !== "activated") return false;
            this.worker = worker;
            this.ready = true;
            this.sendConfiguration();
            return true;
        } catch {
            this.ready = false;
            this.worker = null;
            return false;
        }
    }

    public setToken(token: string | null): void {
        this.cachedToken = token;
        this.sendConfiguration();
    }

    public clear(): void {
        this.cachedToken = null;
        this.sendConfiguration();
    }

    private sendConfiguration(): void {
        if (this.worker === null) return;
        const configuration: MediaProxyConfiguration = {
            token: this.cachedToken,
            homeserverUrl: this.homeserverUrl,
        };
        this.worker.postMessage({ type: "configure", ...configuration });
    }
}
