import type { MatrixClient } from "matrix-js-sdk";
import {
    VerificationPhase,
    VerificationRequestEvent,
    VerifierEvent,
    type KeyBackupInfo,
    type ShowSasCallbacks,
    type VerificationRequest,
    type Verifier,
} from "matrix-js-sdk/lib/crypto-api/index.js";
import { encodeRecoveryKey } from "matrix-js-sdk/lib/crypto-api/recovery-key.js";
import type { Translator } from "../i18n";
import type { MessageKey } from "../i18n/catalog";
import { loadOwnDevices, type DeviceView } from "../matrix/security";
import {
    backupErrorMessageKey,
    reduceVerificationState,
    RecoveryKeyError,
    validateRecoveryKey,
    type SasDisplay,
    type VerificationAction,
    type VerificationUiState,
} from "../security";
import { h, clear } from "./dom";

type BackupStatus = "loading" | "ready" | "missing" | "restoring" | "restored" | "creating" | "created" | "error";

interface BackupState {
    status: BackupStatus;
    info: KeyBackupInfo | null;
    error: MessageKey | null;
    progress: { loaded: number; total: number } | null;
    recoveryKey: string | null;
    copied: boolean;
}

const EMPTY_VERIFICATION: VerificationUiState = { status: "idle" };

export class SecurityPanel {
    private overlay: HTMLElement | null = null;
    private devices: DeviceView[] = [];
    private verification: VerificationUiState = EMPTY_VERIFICATION;
    private request: VerificationRequest | null = null;
    private verifier: Verifier | null = null;
    private sasCallbacks: ShowSasCallbacks | null = null;
    private incoming: VerificationRequest | null = null;
    private backup: BackupState = {
        status: "loading",
        info: null,
        error: null,
        progress: null,
        recoveryKey: null,
        copied: false,
    };
    private loadError = false;
    private loading = false;

    public constructor(
        private readonly client: MatrixClient,
        private readonly t: Translator,
        private readonly onChanged: () => void,
    ) {}

    public get hasIncoming(): boolean {
        return this.incoming !== null;
    }

    public close(): void {
        if (this.overlay !== null) {
            this.overlay.remove();
            this.overlay = null;
        }
        if (this.backup.status === "created") {
            this.backup = {
                ...this.backup,
                status: this.backup.info === null ? "missing" : "ready",
                recoveryKey: null,
                copied: false,
            };
        }
    }

    public handleIncoming(request: VerificationRequest): void {
        if (this.request !== null && this.request.transactionId === request.transactionId) return;
        this.incoming = request;
        this.attachRequest(request);
        this.dispatch({ type: "incoming", deviceId: request.otherDeviceId, deviceName: this.t.t("security.otherDevice") });
        if (this.overlay !== null) this.startRequestFlow();
    }

    public async open(): Promise<void> {
        if (this.overlay !== null) return;
        this.loadError = false;
        this.loading = true;
        this.render();
        await this.refresh();
        if (this.incoming !== null) this.startRequestFlow();
    }

    private dispatch(action: VerificationAction): void {
        this.verification = reduceVerificationState(this.verification, action);
        if (this.overlay !== null) this.render();
    }

    private get crypto() {
        return this.client.getCrypto();
    }

    private async refresh(): Promise<void> {
        try {
            this.devices = await loadOwnDevices(this.client);
            const crypto = this.crypto;
            if (crypto === undefined) {
                this.backup = { ...this.backup, status: "error", error: "security.noCrypto" };
            } else {
                const info = await crypto.getKeyBackupInfo();
                this.backup = {
                    ...this.backup,
                    status: info === null ? "missing" : "ready",
                    info,
                    error: null,
                };
            }
            this.loadError = false;
        } catch {
            this.loadError = true;
        } finally {
            this.loading = false;
            if (this.overlay !== null) this.render();
        }
    }

    private startRequestFlow(): void {
        const request = this.request;
        if (request === null) return;
        void (async () => {
            try {
                if (request.initiatedByMe) {
                    await request.accept();
                    this.dispatch({ type: "accepted" });
                    await this.startSasIfReady();
                }
            } catch {
                this.dispatch({ type: "error", error: "security.error" });
            }
        })();
    }

    private attachRequest(request: VerificationRequest): void {
        if (this.request !== null) {
            this.request.off(VerificationRequestEvent.Change, this.onRequestChange);
        }
        this.request = request;
        request.on(VerificationRequestEvent.Change, this.onRequestChange);
        if (request.verifier !== undefined) this.attachVerifier(request.verifier);
    }

    private readonly onRequestChange = (): void => {
        const request = this.request;
        if (request === null) return;
        if (request.phase === VerificationPhase.Ready && request.initiatedByMe) {
            void this.startSasIfReady();
        }
        if (request.phase === VerificationPhase.Started && request.verifier !== undefined) {
            this.attachVerifier(request.verifier);
        }
        if (request.phase === VerificationPhase.Done) {
            this.incoming = null;
            this.dispatch({ type: "done" });
            this.sasCallbacks = null;
            this.onChanged();
            void this.refresh();
        }
        if (request.phase === VerificationPhase.Cancelled) {
            this.incoming = null;
            if (request.cancellationCode === "m.timeout") this.dispatch({ type: "timeout" });
            else if (this.verification.status !== "done") this.dispatch({ type: "cancelled" });
            this.sasCallbacks = null;
        }
    };

    private async startSasIfReady(): Promise<void> {
        const request = this.request;
        if (request === null || request.phase !== VerificationPhase.Ready || this.verifier !== null) return;
        try {
            const verifier = await request.startVerification("m.sas.v1");
            this.attachVerifier(verifier);
        } catch {
            this.dispatch({ type: "error", error: "security.error" });
        }
    }

    private attachVerifier(verifier: Verifier): void {
        if (this.verifier === verifier) return;
        this.verifier = verifier;
        this.dispatch({ type: "accepted" });
        verifier.on(VerifierEvent.ShowSas, (callbacks) => {
            this.sasCallbacks = callbacks;
            const sas: SasDisplay = {
                ...(callbacks.sas.emoji === undefined
                    ? {}
                    : { emoji: callbacks.sas.emoji.map(([emoji, name]) => ({ emoji, name })) }),
                ...(callbacks.sas.decimal === undefined ? {} : { decimal: callbacks.sas.decimal }),
            };
            this.dispatch({ type: "sas", sas });
        });
        verifier.on(VerifierEvent.Cancel, () => {
            if (this.verification.status !== "done") this.dispatch({ type: "cancelled" });
        });
        void verifier.verify()
            .then(() => {
                this.dispatch({ type: "done" });
                this.onChanged();
                void this.refresh();
            })
            .catch(() => {
                if (this.verification.status !== "cancelled" && this.verification.status !== "timeout") {
                    this.dispatch({ type: "error", error: "security.error" });
                }
            });
    }

    private async confirmSas(): Promise<void> {
        const callbacks = this.sasCallbacks;
        if (callbacks === null) return;
        this.dispatch({ type: "confirming" });
        try {
            await callbacks.confirm();
        } catch {
            this.dispatch({ type: "error", error: "security.error" });
        }
    }

    private async rejectIncoming(): Promise<void> {
        const request = this.incoming;
        this.incoming = null;
        try {
            await request?.cancel({ reason: "User declined", code: "m.user" });
        } catch {
            // Cancellation is best-effort; the local state is cleared regardless.
        }
        this.dispatch({ type: "cancelled" });
        this.onChanged();
    }

    private async cancelVerification(): Promise<void> {
        try {
            if (this.request !== null && this.request.pending) {
                await this.request.cancel({ reason: "User cancelled", code: "m.user" });
            } else {
                this.verifier?.cancel(new Error("User cancelled"));
            }
        } catch {
            // Keep the local cancellation state even when the remote cancel fails.
        }
        this.dispatch({ type: "cancelled" });
    }

    private async restoreBackup(input: HTMLInputElement): Promise<void> {
        const crypto = this.crypto;
        if (crypto === undefined) {
            this.backup = { ...this.backup, status: "error", error: "security.noCrypto" };
            this.render();
            return;
        }
        try {
            const key = validateRecoveryKey(input.value);
            const info = this.backup.info ?? (await crypto.getKeyBackupInfo());
            if (info === null) throw new RecoveryKeyError("missing-backup");
            await crypto.storeSessionBackupPrivateKey(key, info.version);
            this.backup = { ...this.backup, status: "restoring", progress: null, error: null };
            this.render();
            const result = await crypto.restoreKeyBackup({
                progressCallback: (progress) => {
                    if (progress.stage !== "load_keys") return;
                    this.backup = {
                        ...this.backup,
                        progress: { loaded: progress.successes, total: progress.total },
                    };
                    this.render();
                },
            });
            this.backup = {
                ...this.backup,
                status: "restored",
                progress: { loaded: result.imported, total: result.total },
            };
            this.onChanged();
            this.render();
        } catch (error) {
            this.backup = { ...this.backup, status: "ready", error: backupErrorMessageKey(error) };
            this.render();
        }
    }

    private async createBackup(): Promise<void> {
        const crypto = this.crypto;
        if (crypto === undefined) return;
        this.backup = { ...this.backup, status: "creating", error: null };
        this.render();
        try {
            let recoveryKey: string | undefined;
            if (await crypto.isSecretStorageReady()) {
                await crypto.resetKeyBackup();
                const backupKey = await crypto.getSessionBackupPrivateKey();
                recoveryKey = backupKey === null ? undefined : encodeRecoveryKey(backupKey);
            } else {
                const generated = await crypto.createRecoveryKeyFromPassphrase();
                recoveryKey = generated.encodedPrivateKey ?? encodeRecoveryKey(generated.privateKey);
                await crypto.bootstrapSecretStorage({
                    createSecretStorageKey: async () => generated,
                    setupNewSecretStorage: true,
                    setupNewKeyBackup: true,
                });
            }
            if (recoveryKey === undefined) throw new Error("recovery key encoding failed");
            const info = await crypto.getKeyBackupInfo();
            this.backup = {
                status: "created",
                info,
                error: null,
                progress: null,
                recoveryKey,
                copied: false,
            };
            this.onChanged();
            this.render();
        } catch (error) {
            this.backup = { ...this.backup, status: "missing", error: backupErrorMessageKey(error) };
            this.render();
        }
    }

    private async copyRecoveryKey(): Promise<void> {
        const key = this.backup.recoveryKey;
        if (key === null) return;
        try {
            await navigator.clipboard.writeText(key);
            this.backup = { ...this.backup, copied: true };
        } catch {
            this.backup = { ...this.backup, error: "security.copyFailed" };
        }
        this.render();
    }

    private downloadRecoveryKey(): void {
        const key = this.backup.recoveryKey;
        if (key === null) return;
        const url = URL.createObjectURL(new Blob([`${key}\n`], { type: "text/plain" }));
        const link = h("a", { href: url, download: "atrium-recovery-key.txt" });
        link.click();
        window.setTimeout(() => URL.revokeObjectURL(url), 1_000);
    }

    private render(): void {
        if (this.overlay === null) {
            this.overlay = h("div", { className: "modal-backdrop" });
            document.body.append(this.overlay);
        }
        clear(this.overlay);
        const close = h("button", {
            type: "button",
            className: "icon-button modal-close",
            "aria-label": this.t.t("security.close"),
            title: this.t.t("security.close"),
        }, [h("span", { "aria-hidden": "true", text: "×" })]);
        close.addEventListener("click", () => this.close());

        const body = h("div", { className: "security-body" });
        if (this.loading) {
            body.append(h("p", { className: "security-note", text: this.t.t("security.loading") }));
        } else if (this.loadError) {
            body.append(h("p", { className: "security-error", role: "alert", text: this.t.t("security.loadFailed") }));
        } else if (this.crypto === undefined) {
            body.append(h("p", { className: "security-error", role: "alert", text: this.t.t("security.noCrypto") }));
        } else {
            const verification = this.renderVerification();
            body.append(this.renderDevices());
            if (verification !== null) body.append(verification);
            body.append(this.renderBackup());
        }

        this.overlay.append(
            h("section", { className: "modal-card security-panel", role: "dialog", "aria-modal": "true", "aria-labelledby": "security-title" }, [
                h("header", { className: "modal-head" }, [
                    h("h2", { id: "security-title", className: "modal-title", text: this.t.t("security.title") }),
                    close,
                ]),
                body,
            ]),
        );
    }

    private renderDevices(): HTMLElement {
        const section = h("section", { className: "security-section" }, [
            h("h3", { className: "security-heading", text: this.t.t("security.devices") }),
        ]);
        if (this.devices.length === 0) {
            section.append(h("p", { className: "security-note", text: this.t.t("security.loadFailed") }));
            return section;
        }
        const list = h("ul", { className: "device-list" });
        for (const device of this.devices) {
            const label = device.name.length > 0
                ? device.name
                : device.current
                  ? this.t.t("security.thisDevice")
                  : this.t.t("security.unnamedDevice");
            const status = device.blocked
                ? this.t.t("security.blocked")
                : device.verified
                  ? this.t.t("security.verified")
                  : this.t.t("security.unverified");
            const actions: HTMLElement[] = [];
            if (!device.current && !device.verified && !device.blocked) {
                const verify = h("button", { type: "button", className: "secondary-button small", text: this.t.t("security.verify") });
                verify.addEventListener("click", () => {
                    void this.requestDevice(device);
                });
                actions.push(verify);
            }
            list.append(
                h("li", { className: `device${device.current ? " is-current" : ""}` }, [
                    h("div", { className: "device-copy" }, [
                        h("strong", { className: "device-name", text: label }),
                        h("span", { className: `device-status ${device.verified ? "verified" : "unverified"}` }, [
                            device.current ? `${this.t.t("security.currentDevice")} · ` : "",
                            status,
                        ]),
                    ]),
                    h("div", { className: "device-actions" }, actions),
                ]),
            );
        }
        section.append(list);
        return section;
    }

    private async requestDevice(device: DeviceView): Promise<void> {
        const crypto = this.crypto;
        if (crypto === undefined) return;
        this.dispatch({ type: "request", deviceId: device.deviceId, deviceName: device.name });
        try {
            const request = await crypto.requestDeviceVerification(this.client.getSafeUserId(), device.deviceId);
            this.incoming = null;
            this.attachRequest(request);
            this.startRequestFlow();
        } catch {
            this.dispatch({ type: "error", error: "security.error" });
        }
    }

    private renderVerification(): HTMLElement | null {
        const state = this.verification;
        if (state.status === "idle") return null;
        const section = h("section", { className: "security-section" });
        const status = h("p", { className: "security-note", role: "status" });
        if (state.status === "incoming") {
            section.append(
                h("h3", { className: "security-heading", text: this.t.t("security.incoming") }),
                h("p", { className: "security-note", text: this.t.t("security.incomingFrom") }),
            );
            const accept = h("button", { type: "button", className: "primary-button small", text: this.t.t("security.accept") });
            accept.addEventListener("click", () => {
                void (async () => {
                    try {
                        await this.request?.accept();
                        this.incoming = null;
                        this.dispatch({ type: "accepted" });
                        this.onChanged();
                    } catch {
                        this.dispatch({ type: "error", error: "security.error" });
                    }
                })();
            });
            const reject = h("button", { type: "button", className: "secondary-button small", text: this.t.t("security.reject") });
            reject.addEventListener("click", () => {
                void this.rejectIncoming();
            });
            section.append(h("div", { className: "security-actions" }, [accept, reject]));
            return section;
        }
        section.append(h("h3", { className: "security-heading", text: this.t.t("security.verification") }));
        switch (state.status) {
            case "requesting":
                status.textContent = this.t.t("security.waiting");
                break;
            case "waiting":
                status.textContent = this.t.t("security.waiting");
                break;
            case "showing-sas":
                status.remove();
                section.append(
                    h("p", { className: "security-sas-title", text: this.t.t("security.sasTitle") }),
                    this.renderSas(state.sas),
                    h("p", { className: "security-note", text: this.t.t("security.sasHint") }),
                );
                if (state.sas?.emoji !== undefined) {
                    section.append(
                        h("div", { className: "sas-emojis" }, state.sas.emoji.map((item) =>
                            h("span", { className: "sas-emoji", title: item.name, "aria-label": item.name }, [
                                h("span", { className: "sas-emoji-glyph", "aria-hidden": "true", text: item.emoji }),
                                h("span", { className: "sas-emoji-name", text: item.name }),
                            ]),
                        )),
                    );
                }
                const confirm = h("button", { type: "button", className: "primary-button small", text: this.t.t("security.confirm") });
                confirm.addEventListener("click", () => {
                    void this.confirmSas();
                });
                const mismatch = h("button", { type: "button", className: "secondary-button small", text: this.t.t("security.mismatch") });
                mismatch.addEventListener("click", () => {
                    this.sasCallbacks?.mismatch();
                    this.dispatch({ type: "cancelled" });
                });
                const cancel = h("button", { type: "button", className: "menu-action", text: this.t.t("security.cancel") });
                cancel.addEventListener("click", () => {
                    void this.cancelVerification();
                });
                section.append(h("div", { className: "security-actions" }, [confirm, mismatch]), cancel);
                return section;
            case "confirming":
                status.textContent = this.t.t("security.confirming");
                break;
            case "done":
                status.textContent = this.t.t("security.done");
                break;
            case "cancelled":
                status.textContent = this.t.t("security.cancelled");
                break;
            case "timeout":
                status.textContent = this.t.t("security.timeout");
                break;
            case "error":
                status.textContent = this.t.t(state.error ?? "security.error");
                status.className = "security-error";
                break;
        }
        if (status.isConnected || status.textContent) section.append(status);
        return section;
    }

    private renderSas(sas: SasDisplay | undefined): HTMLElement {
        const values = sas?.decimal?.join(" ") ?? "";
        return h("div", { className: "sas-code", "aria-label": values, text: values });
    }

    private renderBackup(): HTMLElement {
        const backup = this.backup;
        const section = h("section", { className: "security-section" }, [
            h("h3", { className: "security-heading", text: this.t.t("security.backup") }),
        ]);
        if (backup.status === "missing") {
            section.append(
                h("p", { className: "security-note", text: this.t.t("security.backupMissing") }),
                h("p", { className: "security-hint", text: this.t.t("security.backupHint") }),
            );
            if (backup.error !== null) {
                section.append(h("p", { className: "security-error", role: "alert", text: this.t.t(backup.error) }));
            }
            const create = h("button", { type: "button", className: "primary-button small", text: this.t.t("security.createBackup") });
            create.addEventListener("click", () => {
                void this.createBackup();
            });
            section.append(create);
            return section;
        }
        if (backup.status === "loading") {
            section.append(h("p", { className: "security-note", text: this.t.t("security.loading") }));
            return section;
        }
        if (backup.status === "error") {
            section.append(h("p", { className: "security-error", role: "alert", text: this.t.t(backup.error ?? "security.restoreFailed") }));
            if (this.backup.info === null) {
                const retry = h("button", { type: "button", className: "secondary-button small", text: this.t.t("security.createBackup") });
                retry.addEventListener("click", () => {
                    void this.createBackup();
                });
                section.append(retry);
            }
            return section;
        }
        if (backup.status === "created" && backup.recoveryKey !== null) {
            section.append(
                h("p", { className: "security-success", role: "status", text: this.t.t("security.backupCreated") }),
                h("p", { className: "security-warning", text: this.t.t("security.recoveryKeyOnce") }),
                h("code", { className: "recovery-key-value", text: backup.recoveryKey }),
            );
            const copy = h("button", { type: "button", className: "secondary-button small", text: this.t.t(backup.copied ? "security.copied" : "security.copyKey") });
            copy.addEventListener("click", () => {
                void this.copyRecoveryKey();
            });
            const download = h("button", { type: "button", className: "secondary-button small", text: this.t.t("security.downloadKey") });
            download.addEventListener("click", () => this.downloadRecoveryKey());
            section.append(h("div", { className: "security-actions" }, [copy, download]));
            if (backup.error !== null) section.append(h("p", { className: "security-error", role: "alert", text: this.t.t(backup.error) }));
            return section;
        }
        if (backup.status === "restored") {
            const imported = backup.progress?.loaded ?? 0;
            section.append(h("p", { className: "security-success", role: "status", text: this.t.t("security.restored", { imported }) }));
        } else if (backup.status === "restoring") {
            const progress = backup.progress;
            section.append(
                h("p", {
                    className: "security-note",
                    role: "status",
                    text: progress === null
                        ? this.t.t("security.restoring")
                        : this.t.t("security.restoreProgress", { loaded: progress.loaded, total: progress.total }),
                }),
            );
        } else if (backup.status === "creating") {
            section.append(h("p", { className: "security-note", role: "status", text: this.t.t("security.creatingBackup") }));
        } else if (backup.info !== null) {
            section.append(
                h("p", { className: "security-success", text: this.t.t("security.backupEnabled") }),
                h("p", { className: "security-note", text: this.t.t("security.backupVersion", { version: backup.info.version }) }),
                h("p", { className: "security-hint", text: this.t.t("security.backupEnabledHint") }),
            );
            if (backup.error !== null) {
                section.append(h("p", { className: "security-error", role: "alert", text: this.t.t(backup.error) }));
            }
            const input = h("input", {
                type: "password",
                className: "security-input",
                "aria-label": this.t.t("security.recoveryKey"),
                placeholder: this.t.t("security.recoveryKeyPlaceholder"),
                autocomplete: "off",
                spellcheck: "false",
            }) as HTMLInputElement;
            const restore = h("button", { type: "button", className: "secondary-button small", text: this.t.t("security.restore") });
            restore.addEventListener("click", () => {
                void this.restoreBackup(input);
            });
            section.append(
                h("label", { className: "security-field" }, [
                    h("span", { className: "security-label", text: this.t.t("security.recoveryKey") }),
                    input,
                ]),
                restore,
            );
        }
        return section;
    }
}
