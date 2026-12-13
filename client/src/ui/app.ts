import { CryptoEvent } from "matrix-js-sdk/lib/crypto-api/index.js";
import type { RoomMessageEventContent } from "matrix-js-sdk/lib/@types/events.js";
import {
    ClientEvent,
    EventType,
    EventTimeline,
    KnownMembership,
    MatrixError,
    MatrixEventEvent,
    NotificationCountType,
    RoomEvent,
    SyncState,
    type SyncStateData,
    type MatrixClient,
    type MatrixEvent,
    type Room,
} from "matrix-js-sdk";
import type { ClientConfig } from "../config";
import { errorMessageKey } from "../errors";
import { loadAttachment, MediaDecryptionError, uploadAttachment } from "../matrix/media";
import {
    mediaPlaybackMode,
    mediaProxySrc,
    MediaProxyBridge,
} from "../media-proxy";
import { loadSecuritySummary, type SecuritySummary } from "../matrix/security";
import {
    attachmentFailureKey,
    attachmentSizeError,
    MAX_ATTACHMENT_LABEL,
} from "../security";
import type { Locale, Translator } from "../i18n";
import { disposeSessionRefresh } from "../matrix/client";
import { logoutClient, type SessionVault } from "../matrix/session";
import { isInvitation, presentTimeline, summarizeRoom, type TimelineItem } from "../matrix/presentation";
import {
    formatUnreadCount,
    groupRooms,
    hasVisibleRooms,
    sanitizeDisplayName,
    type RoomSummary,
} from "../presentation";
import { RoomCreator } from "./create-room";
import { brandMark, initialMark } from "./branding";
import { clear, h } from "./dom";
import { languageSelect } from "./language";
import { SecurityPanel } from "./security";

export interface ChatAppHandlers {
    onSignedOut: (remoteFailed: boolean) => void;
    onSessionExpired: () => void;
}

type StatusTone = "info" | "error";

interface AppStatus {
    message: string;
    tone: StatusTone;
}

export class ChatApp {
    private selectedRoomId: string | null = null;
    private renderedRoomId: string | null = null;
    private filter = "";
    private draft = "";
    private displayName: string;
    private syncState: SyncState | null = null;
    private status: AppStatus | null = null;
    private sending = false;
    private invitePending: string | null = null;
    private loadingOlder = false;
    private view: "list" | "room" = "list";
    private accountMenuOpen = false;
    private sessionExpired = false;

    private roomListEl: HTMLElement | null = null;
    private mainEl: HTMLElement | null = null;
    private timelineEl: HTMLElement | null = null;
    private statusHost: HTMLElement | null = null;
    private syncEl: HTMLElement | null = null;
    private accountEl: HTMLElement | null = null;
    private accountMenuEl: HTMLElement | null = null;
    private accountButton: HTMLButtonElement | null = null;
    private accountNameEls: HTMLElement[] = [];
    private accountInitialEls: HTMLElement[] = [];
    private securityPanel: SecurityPanel | null = null;
    private securitySummary: SecuritySummary = { backupEnabled: false, unverifiedDevices: 0 };
    private securityBadgeEl: HTMLElement | null = null;
    private roomSecurityEl: HTMLElement | null = null;
    private mediaUrls = new Set<string>();
    private composerStatusEl: HTMLElement | null = null;
    private uploading = false;

    private readonly onSync = (state: SyncState, _previous: SyncState | null, data?: SyncStateData): void => {
        this.syncState = state;
        this.renderSyncState();
        if (state === SyncState.Error) {
            const error = data?.error;
            if (error instanceof MatrixError && (error.errcode === "M_UNKNOWN_TOKEN" || error.errcode === "M_MISSING_TOKEN")) {
                if (!this.sessionExpired) {
                    this.sessionExpired = true;
                    this.handlers.onSessionExpired();
                }
                return;
            }
            this.setStatus(this.t.t("sync.error"), "error");
            return;
        }
        if (state === SyncState.Stopped) {
            this.setStatus(this.t.t("sync.error"), "error");
            return;
        }
        if (state !== SyncState.Prepared && state !== SyncState.Syncing && state !== SyncState.Reconnecting) return;
        const previous = this.selectedRoomId;
        this.ensureSelection();
        this.renderRoomList();
        if (this.selectedRoomId !== previous || this.selectedRoomId !== this.renderedRoomId) {
            this.renderConversation("bottom");
        }
    };

    private readonly onTimeline = (event: MatrixEvent, room?: Room): void => {
        if (room === undefined) return;
        if (room.roomId !== this.selectedRoomId) {
            this.renderRoomList();
            return;
        }
        room.setUnreadNotificationCount(NotificationCountType.Total, 0);
        room.setUnreadNotificationCount(NotificationCountType.Highlight, 0);
        const follow = this.isNearBottom() || event.getSender() === this.client.getUserId();
        this.renderTimeline(follow ? "bottom" : "preserve");
        this.renderRoomList();
    };

    private readonly onRoomUpdate = (room: Room): void => {
        this.ensureSelection();
        this.renderRoomList();
        if (room.roomId === this.selectedRoomId) this.renderConversation("preserve");
    };

    private readonly onDecrypted = (event: MatrixEvent): void => {
        if (event.getRoomId() === this.selectedRoomId) this.renderTimeline("preserve");
    };

    private readonly onRedaction = (_event: MatrixEvent, room: Room): void => {
        if (room.roomId === this.selectedRoomId) this.renderTimeline("preserve");
    };

    private readonly onVerificationRequest = (request: import("matrix-js-sdk/lib/crypto-api/index.js").VerificationRequest): void => {
        this.securityPanel?.handleIncoming(request);
        this.renderSecurityBadge();
    };

    private readonly onSecurityDevicesUpdated = (): void => {
        void this.refreshSecuritySummary();
    };

    private readonly onDocumentClick = (event: MouseEvent): void => {
        if (!this.accountMenuOpen) return;
        const target = event.target;
        if (target instanceof Node && this.accountEl?.contains(target)) return;
        this.setAccountMenuOpen(false);
    };

    private readonly onDocumentKeydown = (event: KeyboardEvent): void => {
        if (event.key === "Escape" && this.accountMenuOpen) this.setAccountMenuOpen(false);
    };

    public constructor(
        private readonly root: HTMLElement,
        private readonly client: MatrixClient,
        private readonly config: ClientConfig,
        private readonly t: Translator,
        private readonly vault: SessionVault,
        private readonly mediaProxy: MediaProxyBridge,
        private readonly handlers: ChatAppHandlers,
    ) {
        this.displayName = t.t("account.unnamed");
    }

    public mount(): void {
        this.root.classList.add("client");
        this.root.dataset.view = this.view;
        this.client.on(ClientEvent.Sync, this.onSync);
        this.client.on(ClientEvent.Room, this.onRoomUpdate);
        this.client.on(RoomEvent.Timeline, this.onTimeline);
        this.client.on(RoomEvent.Name, this.onRoomUpdate);
        this.client.on(RoomEvent.MyMembership, this.onRoomUpdate);
        this.client.on(RoomEvent.Redaction, this.onRedaction);
        this.client.on(MatrixEventEvent.Decrypted, this.onDecrypted);
        this.client.on(CryptoEvent.VerificationRequestReceived, this.onVerificationRequest);
        this.client.on(CryptoEvent.DevicesUpdated, this.onSecurityDevicesUpdated);
        this.client.on(CryptoEvent.KeyBackupStatus, this.onSecurityDevicesUpdated);
        document.addEventListener("click", this.onDocumentClick);
        document.addEventListener("keydown", this.onDocumentKeydown);
        this.securityPanel = new SecurityPanel(this.client, this.t, () => {
            void this.refreshSecuritySummary();
        });
        this.ensureSelection();
        this.renderAll();
        void this.loadDisplayName();
        void this.refreshSecuritySummary();
    }

    public destroy(): void {
        this.client.off(ClientEvent.Sync, this.onSync);
        this.client.off(ClientEvent.Room, this.onRoomUpdate);
        this.client.off(RoomEvent.Timeline, this.onTimeline);
        this.client.off(RoomEvent.Name, this.onRoomUpdate);
        this.client.off(RoomEvent.MyMembership, this.onRoomUpdate);
        this.client.off(RoomEvent.Redaction, this.onRedaction);
        this.client.off(MatrixEventEvent.Decrypted, this.onDecrypted);
        this.client.off(CryptoEvent.VerificationRequestReceived, this.onVerificationRequest);
        this.client.off(CryptoEvent.DevicesUpdated, this.onSecurityDevicesUpdated);
        this.client.off(CryptoEvent.KeyBackupStatus, this.onSecurityDevicesUpdated);
        this.securityPanel?.close();
        this.revokeMedia();
        document.removeEventListener("click", this.onDocumentClick);
        document.removeEventListener("keydown", this.onDocumentKeydown);
    }

    private async loadDisplayName(): Promise<void> {
        try {
            const profile = await this.client.getProfileInfo(this.client.getSafeUserId());
            this.displayName = sanitizeDisplayName(profile.displayname, this.t.t("account.unnamed"));
        } catch {
            this.displayName = this.t.t("account.unnamed");
        }
        this.renderAccount();
    }

    private ensureSelection(): void {
        const rooms = this.client.getRooms();
        const current = this.selectedRoomId ?? undefined;
        if (current !== undefined && rooms.some((room) => room.roomId === current)) return;
        const joined = rooms.filter((room) => room.getMyMembership() === KnownMembership.Join);
        const invited = rooms.filter((room) => room.getMyMembership() === KnownMembership.Invite);
        const first =
            joined.find((room) => !room.isSpaceRoom()) ?? joined[0] ?? invited[0];
        this.selectedRoomId = first?.roomId ?? null;
    }

    private renderAll(): void {
        this.root.dataset.view = this.view;
        const sidebar = this.renderSidebar();
        this.mainEl = h("main", { className: "main-pane", id: "main-content" });
        this.root.replaceChildren(sidebar, this.mainEl);
        this.renderRoomList();
        this.renderSyncState();
        this.renderAccount();
        this.renderConversation("bottom");
    }

    private renderSidebar(): HTMLElement {
        this.roomListEl = h("nav", { className: "room-list", "aria-label": this.t.t("rooms.title") });
        this.syncEl = h("span", { className: "sync-state", hidden: true, role: "status" });
        this.accountButton = h("button", {
            type: "button",
            className: "account-button",
            "aria-expanded": "false",
            "aria-controls": "account-menu",
            "aria-label": this.t.t("account.menu"),
        });
        const avatar = h("span", { className: "avatar", "aria-hidden": "true", text: initialMark(this.displayName) });
        const name = h("span", { className: "account-name", text: this.displayName });
        const role = h("span", { className: "account-role", text: this.t.t("account.label") });
        this.accountNameEls = [name];
        this.accountInitialEls = [avatar];
        this.accountButton.append(avatar, h("span", { className: "account-text" }, [name, role]));
        this.accountButton.addEventListener("click", () => this.setAccountMenuOpen(!this.accountMenuOpen));

        this.accountMenuEl = this.renderAccountMenu();
        this.accountMenuEl.hidden = !this.accountMenuOpen;
        this.accountEl = h("div", { className: "account" }, [this.accountButton, this.accountMenuEl]);

        const search = h("input", {
            type: "search",
            className: "search-input",
            "aria-label": this.t.t("rooms.searchLabel"),
            placeholder: this.t.t("rooms.searchPlaceholder"),
            autocomplete: "off",
            spellcheck: "false",
        }) as HTMLInputElement;
        search.value = this.filter;
        search.addEventListener("input", () => {
            this.filter = search.value;
            this.renderRoomList();
        });

        const createRoom = h("button", {
            type: "button",
            className: "secondary-button small new-room-button",
            text: this.t.t("rooms.new"),
        });
        createRoom.addEventListener("click", () => this.openRoomCreator());

        return h("aside", { className: "sidebar", "aria-label": this.t.t("rooms.title") }, [
            h("header", { className: "brand-header" }, [
                brandMark(this.config),
                h("div", { className: "brand-copy" }, [
                    h("strong", { className: "brand-name", text: this.config.brandName }),
                    this.syncEl,
                ]),
            ]),
            h("div", { className: "search-wrap" }, [search]),
            h("div", { className: "sidebar-actions" }, [createRoom]),
            this.roomListEl,
            this.accountEl,
        ]);
    }

    private renderAccountMenu(): HTMLElement {
        const menuName = h("strong", { className: "menu-name", text: this.displayName });
        const menuRole = h("span", { className: "menu-role", text: this.t.t("account.label") });
        this.accountNameEls.push(menuName);

        const language = languageSelect(this.t, "language-select menu-language", (locale) => {
            this.changeLocale(locale);
        });
        this.securityBadgeEl = h("span", {
            className: "badge badge-unread security-badge",
            "aria-label": this.t.t("security.incoming"),
            hidden: !this.securityPanel?.hasIncoming,
            text: "!",
        });
        const security = h("button", {
            type: "button",
            className: "menu-action security-action",
        }, [h("span", { text: this.t.t("security.button") }), this.securityBadgeEl]);
        security.addEventListener("click", () => this.openSecurity());

        const logout = h("button", {
            type: "button",
            className: "menu-action",
        }, [this.t.t("account.logout")]);
        logout.addEventListener("click", () => {
            void this.handleLogout();
        });

        return h("div", {
            className: "account-menu",
            id: "account-menu",
            role: "group",
            "aria-label": this.t.t("account.menu"),
        }, [
            h("div", { className: "menu-identity" }, [menuName, menuRole]),
            h("label", { className: "menu-language" }, [
                h("span", { className: "menu-label", text: this.t.t("language.label") }),
                language,
            ]),
            security,
            logout,
        ]);
    }

    private renderAccount(): void {
        for (const name of this.accountNameEls) name.textContent = this.displayName;
        for (const initial of this.accountInitialEls) initial.textContent = initialMark(this.displayName);
        if (this.accountButton !== null) {
            const avatar = this.accountButton.querySelector(".avatar");
            if (avatar !== null) avatar.textContent = initialMark(this.displayName);
        }
    }

    private setAccountMenuOpen(open: boolean): void {
        this.accountMenuOpen = open;
        if (this.accountMenuEl !== null) this.accountMenuEl.hidden = !open;
        if (this.accountButton !== null) this.accountButton.setAttribute("aria-expanded", String(open));
        if (open) {
            const first = this.accountMenuEl?.querySelector<HTMLElement>(".menu-language select");
            first?.focus();
        }
    }

    private async refreshSecuritySummary(): Promise<void> {
        try {
            this.securitySummary = await loadSecuritySummary(this.client);
        } catch {
            this.securitySummary = { backupEnabled: false, unverifiedDevices: 0 };
        }
        this.renderSecurityBadge();
        this.renderRoomSecurity();
    }

    private renderSecurityBadge(): void {
        if (this.securityBadgeEl === null) return;
        this.securityBadgeEl.hidden = !(this.securityPanel?.hasIncoming ?? false);
    }

    private renderRoomSecurity(): void {
        if (this.roomSecurityEl === null) return;
        clear(this.roomSecurityEl);
        if (!this.securitySummary.backupEnabled) {
            this.roomSecurityEl.append(
                h("p", { className: "security-warning", text: this.t.t("security.roomNoBackup") }),
            );
        }
        if (this.securitySummary.unverifiedDevices > 0) {
            this.roomSecurityEl.append(
                h("p", { className: "security-warning", text: this.t.t("security.roomUnverified") }),
            );
        }
    }

    private openSecurity(): void {
        this.setAccountMenuOpen(false);
        if (this.securityPanel === null) {
            this.securityPanel = new SecurityPanel(this.client, this.t, () => {
                void this.refreshSecuritySummary();
            });
        }
        void this.securityPanel.open();
    }

    private openRoomCreator(): void {
        this.setAccountMenuOpen(false);
        new RoomCreator(this.client, this.t, (roomId) => {
            if (roomId !== null) {
                this.selectedRoomId = roomId;
                this.view = "room";
                this.setStatus(this.t.t("rooms.created"), "info");
            }
            this.root.dataset.view = this.view;
            this.renderRoomList();
            this.renderConversation("bottom");
        }).open();
    }

    private revokeMedia(): void {
        for (const url of this.mediaUrls) URL.revokeObjectURL(url);
        this.mediaUrls.clear();
    }

    private changeLocale(locale: Locale): void {
        this.t.setLocale(locale);
        document.documentElement.lang = locale;
        this.accountMenuOpen = false;
        this.renderAll();
    }

    private renderSyncState(): void {
        if (this.syncEl === null) return;
        let label = "";
        let tone = "";
        switch (this.syncState) {
            case null:
                label = this.t.t("sync.connecting");
                tone = "pending";
                break;
            case SyncState.Reconnecting:
            case SyncState.Catchup:
                label = this.t.t("sync.reconnecting");
                tone = "pending";
                break;
            case SyncState.Error:
                label = this.t.t("sync.error");
                tone = "error";
                break;
            default:
                break;
        }
        this.syncEl.textContent = label;
        this.syncEl.className = `sync-state ${tone}`;
        this.syncEl.hidden = label.length === 0;
    }

    private renderRoomList(): void {
        if (this.roomListEl === null) return;
        clear(this.roomListEl);

        const rooms: RoomSummary[] = this.client
            .getRooms()
            .filter((room) => {
                const membership = room.getMyMembership();
                return membership === KnownMembership.Join || membership === KnownMembership.Invite;
            })
            .map((room) => summarizeRoom(room, this.t));
        const groups = groupRooms(rooms, this.filter);
        if (rooms.length === 0) {
            this.roomListEl.append(h("p", { className: "list-empty", text: this.t.t("rooms.empty") }));
            return;
        }
        if (!hasVisibleRooms(groups)) {
            this.roomListEl.append(h("p", { className: "list-empty", text: this.t.t("rooms.noResults") }));
            return;
        }

        this.appendSection(groups.invites, this.t.t("rooms.sectionInvites"));
        this.appendSection(groups.spaces, this.t.t("rooms.sectionSpaces"));
        this.appendSection(groups.conversations, this.t.t("rooms.sectionConversations"));
    }

    private appendSection(rooms: RoomSummary[], title: string): void {
        if (rooms.length === 0 || this.roomListEl === null) return;
        const section = h("section", { className: "room-section" }, [
            h("h2", { className: "section-title", text: title }),
        ]);
        for (const room of rooms) section.append(this.renderRoomButton(room));
        this.roomListEl.append(section);
    }

    private renderRoomButton(room: RoomSummary): HTMLElement {
        const selected = room.id === this.selectedRoomId;
        const badges: HTMLElement[] = [];
        if (room.isInvite) {
            badges.push(h("span", { className: "badge badge-invite", text: this.t.t("rooms.inviteBadge") }));
        }
        if (room.encrypted) {
            badges.push(
                h("span", {
                    className: "badge badge-encrypted",
                    "aria-label": this.t.t("rooms.encrypted"),
                    title: this.t.t("rooms.encrypted"),
                    text: "•",
                }),
            );
        }
        if (room.unread > 0) {
            badges.push(
                h("span", {
                    className: "badge badge-unread",
                    "aria-label": this.t.t("rooms.unread", { count: room.unread }),
                    text: formatUnreadCount(room.unread),
                }),
            );
        }
        const button = h(
            "button",
            {
                type: "button",
                className: `room-item${selected ? " is-selected" : ""}${room.isInvite ? " is-invite" : ""}`,
                "aria-current": selected ? "true" : undefined,
                "data-room-id": room.id,
            },
            [h("span", { className: "room-name", text: room.name }), ...(badges.length === 0 ? [] : [h("span", { className: "badges" }, badges)])],
        );
        button.addEventListener("click", () => this.openRoom(room.id));
        return button;
    }

    public refreshMediaPlayback(): void {
        if (this.selectedRoomId !== null) this.renderTimeline("preserve");
    }

    private openRoom(roomId: string): void {
        const room = this.client.getRoom(roomId);
        if (room !== null) {
            room.setUnreadNotificationCount(NotificationCountType.Total, 0);
            room.setUnreadNotificationCount(NotificationCountType.Highlight, 0);
        }
        if (this.selectedRoomId !== roomId) {
            this.selectedRoomId = roomId;
            this.draft = "";
            this.status = null;
        }
        this.view = "room";
        this.root.dataset.view = this.view;
        this.setAccountMenuOpen(false);
        this.renderRoomList();
        this.renderConversation("bottom");
        this.mainEl?.querySelector<HTMLElement>(".timeline-scroll")?.focus();
    }

    private backToList(): void {
        this.view = "list";
        this.root.dataset.view = this.view;
        this.renderRoomList();
        this.roomListEl?.querySelector<HTMLElement>('[aria-current="true"]')?.focus();
    }

    private renderConversation(scrollMode: "bottom" | "preserve"): void {
        if (this.mainEl === null) return;
        const room = this.selectedRoomId === null ? null : this.client.getRoom(this.selectedRoomId);
        clear(this.mainEl);
        this.renderedRoomId = room?.roomId ?? null;

        this.statusHost = h("div", { className: "status-host", "aria-live": "polite" });
        this.mainEl.append(this.statusHost);
        this.renderStatus();

        if (room === null) {
            this.mainEl.append(
                h("div", { className: "empty-pane" }, [
                    h("h1", { className: "empty-title", text: this.t.t("rooms.title") }),
                    h("p", { className: "empty-text", text: this.t.t("room.selectPrompt") }),
                ]),
            );
            return;
        }

        const summary = summarizeRoom(room, this.t);
        const invite = isInvitation(room);
        const back = h("button", {
            type: "button",
            className: "icon-button back-button",
            "aria-label": this.t.t("room.back"),
            title: this.t.t("room.back"),
        }, [h("span", { "aria-hidden": "true", text: "←" })]);
        back.addEventListener("click", () => this.backToList());

        const chips: HTMLElement[] = [];
        if (summary.encrypted) {
            chips.push(
                h("span", { className: "chip chip-encrypted" }, [
                    h("span", { className: "chip-dot", "aria-hidden": "true" }),
                    this.t.t("rooms.encrypted"),
                ]),
            );
        }
        if (invite) {
            chips.push(h("span", { className: "chip chip-invite", text: this.t.t("rooms.inviteBadge") }));
        }

        const header = h("header", { className: "room-header" }, [
            back,
            h("div", { className: "room-heading" }, [
                h("h1", { className: "room-title", id: "conversation-title", text: summary.name }),
                h("div", { className: "room-chips" }, chips),
            ]),
        ]);

        if (invite) {
            header.append(this.renderInviteActions(room));
        }

        const section = h("section", { className: "conversation", "aria-labelledby": "conversation-title" }, [
            header,
        ]);

        if (summary.encrypted) {
            section.append(h("p", { className: "encryption-notice", text: this.t.t("room.encryptedNotice") }));
            this.roomSecurityEl = h("div", { className: "room-security" });
            section.append(this.roomSecurityEl);
            this.renderRoomSecurity();
        }

        if (invite) {
            section.append(
                h("div", { className: "invite-prompt" }, [
                    h("p", { text: this.t.t("rooms.invitePrompt") }),
                    this.renderInviteActions(room, true),
                ]),
            );
            this.mainEl.append(section);
            return;
        }

        this.timelineEl = h("div", {
            className: "timeline-scroll",
            role: "log",
            "aria-live": "polite",
            "aria-labelledby": "conversation-title",
            tabindex: 0,
        });
        section.append(this.timelineEl);
        section.append(this.renderComposer(room, summary.encrypted));
        this.mainEl.append(section);
        this.renderTimeline(scrollMode);
    }

    private renderInviteActions(room: Room, compact = false): HTMLElement {
        const busy = this.invitePending !== null;
        const accept = h("button", {
            type: "button",
            className: "primary-button small",
            disabled: busy,
        }, [this.t.t("rooms.accept")]);
        accept.addEventListener("click", () => {
            void this.respondToInvite(room, true);
        });
        const decline = h("button", {
            type: "button",
            className: "secondary-button small",
            disabled: busy,
        }, [this.t.t("rooms.decline")]);
        decline.addEventListener("click", () => {
            void this.respondToInvite(room, false);
        });
        return h("div", { className: compact ? "invite-actions compact" : "invite-actions" }, [accept, decline]);
    }

    private renderComposer(room: Room, encrypted: boolean): HTMLElement {
        const cryptoAvailable = this.client.getCrypto() !== undefined;
        const blocked = encrypted && !cryptoAvailable;
        const textarea = h("textarea", {
            className: "composer-input",
            rows: 1,
            "aria-label": this.t.t("composer.placeholder"),
            placeholder: this.t.t("composer.placeholder"),
            disabled: blocked,
        }) as HTMLTextAreaElement;
        textarea.value = this.draft;
        textarea.addEventListener("input", () => {
            this.draft = textarea.value;
        });

        const send = h("button", {
            type: "submit",
            className: "primary-button send-button",
            disabled: blocked || this.sending,
        }, [this.sending ? this.t.t("composer.sending") : this.t.t("composer.send")]);

        const fileInput = h("input", {
            type: "file",
            className: "file-input",
            "aria-label": this.t.t("media.attach"),
            hidden: true,
        }) as HTMLInputElement;
        const attach = h("button", {
            type: "button",
            className: "secondary-button attach-button",
            "aria-label": this.t.t("media.attach"),
            title: this.t.t("media.attach"),
            disabled: blocked || this.uploading,
        }, [this.t.t("media.attach")]);
        attach.addEventListener("click", () => fileInput.click());
        fileInput.addEventListener("change", () => {
            const file = fileInput.files?.[0];
            if (file === undefined) return;
            void this.sendAttachment(room, file, fileInput, attach);
        });
        this.composerStatusEl = h("p", { className: "composer-status", role: "status" });

        const form = h("form", { className: "composer" }, [
            textarea,
            fileInput,
            attach,
            send,
            h("p", { className: "composer-hint", text: this.t.t("composer.hint") }),
            this.composerStatusEl,
        ]);
        textarea.addEventListener("keydown", (event) => {
            if (event.key === "Enter" && !event.shiftKey) {
                event.preventDefault();
                if (!event.isComposing) form.requestSubmit();
            }
        });
        form.addEventListener("submit", (event) => {
            event.preventDefault();
            void this.sendMessage(room, textarea, send);
        });

        if (!blocked) return form;
        const wrapper = h("div", { className: "composer-wrap" });
        wrapper.append(
            form,
            h("p", { className: "composer-warning", role: "alert", text: this.t.t("room.encryptedUnavailable") }),
        );
        return wrapper;
    }

    private async sendMessage(room: Room, textarea: HTMLTextAreaElement, button: HTMLButtonElement): Promise<void> {
        const body = textarea.value.trim();
        if (body.length === 0 || this.sending) return;
        if (room.hasEncryptionStateEvent() && this.client.getCrypto() === undefined) {
            this.setStatus(this.t.t("error.encryptionUnavailable"), "error");
            return;
        }
        this.sending = true;
        button.disabled = true;
        button.textContent = this.t.t("composer.sending");
        textarea.value = "";
        this.draft = "";
        try {
            await this.client.sendTextMessage(room.roomId, body);
            this.setStatus(null);
        } catch (error) {
            this.draft = body;
            if (textarea.isConnected) textarea.value = body;
            this.setStatus(this.t.t(errorMessageKey(error)), "error");
        } finally {
            this.sending = false;
            if (button.isConnected) {
                button.disabled = false;
                button.textContent = this.t.t("composer.send");
            }
        }
    }

    private async sendAttachment(
        room: Room,
        file: File,
        input: HTMLInputElement,
        button: HTMLButtonElement,
    ): Promise<void> {
        if (this.uploading) return;
        if (room.hasEncryptionStateEvent() && this.client.getCrypto() === undefined) {
            this.setComposerStatus(this.t.t("error.encryptionUnavailable"), "error");
            return;
        }
        const sizeError = attachmentSizeError(file.size);
        if (sizeError !== null) {
            this.setComposerStatus(this.t.t(sizeError, { size: MAX_ATTACHMENT_LABEL }), "error");
            input.value = "";
            return;
        }
        this.uploading = true;
        button.disabled = true;
        this.setComposerStatus(this.t.t("media.uploading"), "info");
        try {
            const content = await uploadAttachment(this.client, file, room.hasEncryptionStateEvent());
            await this.client.sendEvent(room.roomId, EventType.RoomMessage, content as RoomMessageEventContent);
            this.setComposerStatus(this.t.t("media.sent"), "info");
            this.renderRoomList();
            this.renderTimeline("bottom");
        } catch {
            this.setComposerStatus(this.t.t("media.uploadFailed"), "error");
        } finally {
            this.uploading = false;
            input.value = "";
            if (button.isConnected) button.disabled = false;
        }
    }

    private setComposerStatus(message: string, tone: "info" | "error"): void {
        if (this.composerStatusEl === null) return;
        this.composerStatusEl.textContent = message;
        this.composerStatusEl.className = `composer-status ${tone}`;
    }

    private async respondToInvite(room: Room, accept: boolean): Promise<void> {
        if (this.invitePending !== null) return;
        this.invitePending = room.roomId;
        this.setStatus(this.t.t("rooms.processing"));
        this.renderConversation("bottom");
        try {
            if (accept) {
                await this.client.joinRoom(room.roomId);
            } else {
                await this.client.leave(room.roomId);
                this.selectedRoomId = null;
                this.view = "list";
            }
            this.setStatus(null);
        } catch (error) {
            this.setStatus(this.t.t(errorMessageKey(error)), "error");
        } finally {
            this.invitePending = null;
            this.ensureSelection();
            this.renderAll();
        }
    }

    private renderTimeline(mode: "bottom" | "preserve"): void {
        const room = this.selectedRoomId === null ? null : this.client.getRoom(this.selectedRoomId);
        const timeline = this.timelineEl;
        if (room === null || timeline === null) return;

        const previousTop = timeline.scrollTop;
        const previousHeight = timeline.scrollHeight;

        this.revokeMedia();
        clear(timeline);
        const canPaginate = room.getLiveTimeline().getPaginationToken(EventTimeline.BACKWARDS) !== null;
        if (canPaginate || this.loadingOlder) {
            const older = h("button", {
                type: "button",
                className: "load-older",
                disabled: this.loadingOlder,
                "aria-busy": this.loadingOlder ? "true" : undefined,
            }, [this.loadingOlder ? this.t.t("room.loading") : this.t.t("room.loadOlder")]);
            older.addEventListener("click", () => {
                void this.loadOlder(room);
            });
            timeline.append(older);
        }

        const items = presentTimeline(room, this.client.getUserId(), this.t);
        if (items.length === 0) {
            timeline.append(h("p", { className: "timeline-empty", text: this.t.t("room.noMessages") }));
        } else {
            const fragment = document.createDocumentFragment();
            for (const item of items) fragment.append(this.renderMessage(item));
            timeline.append(fragment);
        }

        if (mode === "bottom") {
            timeline.scrollTop = timeline.scrollHeight;
        } else {
            timeline.scrollTop = previousTop + (timeline.scrollHeight - previousHeight);
        }
    }

    private renderMessage(item: TimelineItem): HTMLElement {
        const meta = item.kind === "undecryptable" || item.kind === "decrypting" || item.kind === "redacted" || item.kind === "unsupported";
        const children: HTMLElement[] = [
            h("header", { className: "message-head" }, [
                h("span", { className: "message-sender", text: item.sender }),
                h("time", {
                    className: "message-time",
                    datetime: new Date(item.timestamp).toISOString(),
                    text: item.time,
                }),
            ]),
        ];
        if (item.attachment === undefined) {
            children.push(h("p", { className: "message-body", dir: "auto", text: item.body }));
        } else {
            const host = h("div", { className: `attachment attachment-${item.attachment.kind}` });
            const loading = h("p", { className: "attachment-status", role: "status", text: this.t.t("media.loading") });
            host.append(loading, h("p", { className: "attachment-name", text: item.attachment.filename }));
            children.push(host);
            window.setTimeout(() => {
                void this.loadAttachmentInto(host, item.attachment!);
            }, 0);
        }
        return h(
            "article",
            {
                className: `message kind-${item.kind}${item.own ? " own" : ""}${meta ? " meta" : ""}`,
                "data-event-id": item.id,
            },
            children,
        );
    }

    private async loadAttachmentInto(
        host: HTMLElement,
        attachment: NonNullable<TimelineItem["attachment"]>,
        allowProxy = true,
    ): Promise<void> {
        if (allowProxy && mediaPlaybackMode(attachment.kind, attachment.encryptedFile !== undefined, this.mediaProxy.isReady) === "proxy") {
            const src = attachment.mxcUrl === undefined ? null : mediaProxySrc(attachment.mxcUrl);
            if (src !== null) {
                this.renderMediaElement(host, attachment, src, null, true);
                return;
            }
        }
        try {
            const { blob, mimetype } = await loadAttachment(this.client, attachment);
            const url = URL.createObjectURL(blob);
            this.mediaUrls.add(url);
            if (!host.isConnected) {
                URL.revokeObjectURL(url);
                this.mediaUrls.delete(url);
                return;
            }
            this.renderMediaElement(host, attachment, url, mimetype, false);
        } catch (error) {
            if (!host.isConnected) return;
            clear(host);
            host.append(
                h("p", {
                    className: "attachment-status security-error",
                    role: "alert",
                    text: this.t.t(
                        attachmentFailureKey(
                            attachment.kind,
                            error instanceof MediaDecryptionError
                                ? "decrypt"
                                : attachment.kind === "video"
                                  ? "unsupported"
                                  : "load",
                        ),
                    ),
                }),
            );
        }
    }

    private renderMediaElement(
        host: HTMLElement,
        attachment: NonNullable<TimelineItem["attachment"]>,
        src: string,
        mimetype: string | null,
        proxied: boolean,
    ): void {
        clear(host);
        if (attachment.kind === "image") {
            host.append(
                h("img", {
                    className: "attachment-image",
                    src,
                    alt: this.t.t("media.imageAlt", { name: attachment.filename }),
                    loading: "lazy",
                }),
            );
        } else if (attachment.kind === "audio" || attachment.kind === "video") {
            const element =
                attachment.kind === "audio"
                    ? h("audio", {
                          className: "attachment-audio",
                          controls: true,
                          src,
                          "aria-label": this.t.t("media.audio"),
                          preload: "metadata",
                      })
                    : h("video", {
                          className: "attachment-video",
                          controls: true,
                          src,
                          playsinline: true,
                          preload: "metadata",
                          "aria-label": this.t.t("media.videoAlt", { name: attachment.filename }),
                      });
            let failed = false;
            element.addEventListener("error", () => {
                if (failed || !host.isConnected) return;
                failed = true;
                if (proxied) {
                    clear(host);
                    host.append(h("p", { className: "attachment-status", role: "status", text: this.t.t("media.loading") }));
                    void this.loadAttachmentInto(host, attachment, false);
                    return;
                }
                clear(host);
                host.append(
                    h("p", {
                        className: "attachment-status security-error",
                        role: "alert",
                        text: this.t.t(attachmentFailureKey(attachment.kind, "unsupported")),
                    }),
                );
            });
            host.append(element);
        } else {
            host.append(
                h("a", {
                    className: "attachment-download",
                    href: src,
                    download: attachment.filename,
                    text: `${this.t.t("media.download")} · ${attachment.filename}`,
                }),
            );
        }
        if (mimetype !== null) host.append(h("p", { className: "attachment-meta", text: mimetype }));
    }

    private async loadOlder(room: Room): Promise<void> {
        if (this.loadingOlder) return;
        this.loadingOlder = true;
        this.renderTimeline("preserve");
        try {
            await this.client.paginateEventTimeline(room.getLiveTimeline(), {
                backwards: true,
                limit: 30,
            });
        } catch (error) {
            this.setStatus(this.t.t(errorMessageKey(error)), "error");
        } finally {
            this.loadingOlder = false;
            this.renderTimeline("preserve");
        }
    }

    private isNearBottom(): boolean {
        const timeline = this.timelineEl;
        if (timeline === null) return true;
        return timeline.scrollHeight - timeline.scrollTop - timeline.clientHeight < 120;
    }

    private renderStatus(): void {
        if (this.statusHost === null) return;
        clear(this.statusHost);
        if (this.status === null) return;
        this.statusHost.append(
            h("div", {
                className: `status-banner ${this.status.tone}`,
                role: this.status.tone === "error" ? "alert" : "status",
                text: this.status.message,
            }),
        );
    }

    private setStatus(message: string | null, tone: StatusTone = "info"): void {
        this.status = message === null ? null : { message, tone };
        this.renderStatus();
    }

    private async handleLogout(): Promise<void> {
        this.setStatus(this.t.t("account.loggingOut"));
        this.mediaProxy.clear();
        disposeSessionRefresh(this.client);
        const outcome = await logoutClient(this.client, this.vault);
        this.destroy();
        this.handlers.onSignedOut(outcome.remoteFailed);
    }
}
