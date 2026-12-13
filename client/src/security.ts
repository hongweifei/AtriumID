import { MatrixError } from "matrix-js-sdk";
import { decodeRecoveryKey } from "matrix-js-sdk/lib/crypto-api/recovery-key.js";
import type { MessageKey } from "./i18n/catalog";

export interface SasEmoji {
    emoji: string;
    name: string;
}

export interface SasDisplay {
    emoji?: SasEmoji[];
    decimal?: [number, number, number];
}

export type VerificationStatus =
    | "idle"
    | "requesting"
    | "incoming"
    | "waiting"
    | "confirming"
    | "showing-sas"
    | "done"
    | "cancelled"
    | "timeout"
    | "error";

export interface VerificationUiState {
    status: VerificationStatus;
    deviceId?: string;
    deviceName?: string;
    sas?: SasDisplay;
    error?: MessageKey;
}

export type VerificationAction =
    | { type: "request"; deviceId: string; deviceName: string }
    | { type: "incoming"; deviceId?: string; deviceName?: string }
    | { type: "accepted" }
    | { type: "sas"; sas: SasDisplay; deviceId?: string; deviceName?: string }
    | { type: "confirming" }
    | { type: "done" }
    | { type: "cancelled" }
    | { type: "timeout" }
    | { type: "error"; error: MessageKey }
    | { type: "reset" };

const EMPTY: VerificationUiState = { status: "idle" };

export function reduceVerificationState(state: VerificationUiState, action: VerificationAction): VerificationUiState {
    switch (action.type) {
        case "reset":
            return EMPTY;
        case "request":
            return { status: "requesting", deviceId: action.deviceId, deviceName: action.deviceName };
        case "incoming":
            return { status: "incoming", deviceId: action.deviceId, deviceName: action.deviceName };
        case "accepted":
            return { ...state, status: "waiting" };
        case "sas":
            return {
                ...state,
                status: "showing-sas",
                sas: action.sas,
                ...(action.deviceId === undefined ? {} : { deviceId: action.deviceId }),
                ...(action.deviceName === undefined ? {} : { deviceName: action.deviceName }),
            };
        case "confirming":
            return { ...state, status: "confirming" };
        case "done":
            return { status: "done", deviceId: state.deviceId, deviceName: state.deviceName };
        case "cancelled":
            return { status: "cancelled", deviceId: state.deviceId, deviceName: state.deviceName };
        case "timeout":
            return { status: "timeout", deviceId: state.deviceId, deviceName: state.deviceName };
        case "error":
            return { status: "error", deviceId: state.deviceId, deviceName: state.deviceName, error: action.error };
    }
}

export class RecoveryKeyError extends Error {
    public readonly kind: "invalid" | "missing-backup" | "wrong-key" | "generic";

    public constructor(kind: "invalid" | "missing-backup" | "wrong-key" | "generic") {
        super(kind);
        this.name = "RecoveryKeyError";
        this.kind = kind;
    }

    public get messageKey(): MessageKey {
        switch (this.kind) {
            case "invalid":
                return "security.invalidRecoveryKey";
            case "missing-backup":
                return "security.noBackup";
            case "wrong-key":
                return "security.wrongKey";
            case "generic":
                return "security.restoreFailed";
        }
    }
}

export function validateRecoveryKey(input: string): Uint8Array<ArrayBuffer> {
    const trimmed = input.trim();
    if (trimmed.length === 0) throw new RecoveryKeyError("invalid");
    try {
        const key = decodeRecoveryKey(trimmed);
        if (key.length !== 32) throw new RecoveryKeyError("invalid");
        return key;
    } catch {
        throw new RecoveryKeyError("invalid");
    }
}

export function backupErrorMessageKey(error: unknown): MessageKey {
    if (error instanceof RecoveryKeyError) return error.messageKey;
    if (error instanceof MatrixError) {
        switch (error.errcode) {
            case "M_NOT_FOUND":
                return "security.noBackup";
            case "M_FORBIDDEN":
                return "security.wrongKey";
            case "M_WRONG_ROOM_KEYS_VERSION":
                return "security.backupVersionMismatch";
        }
    }
    return "security.restoreFailed";
}

export interface CreateRoomInput {
    name: string;
    invitesText: string;
    isPrivate: boolean;
}

export interface CreateRoomValidation {
    ok: boolean;
    name: string;
    invites: string[];
    isPrivate: boolean;
    errors: Partial<Record<"name" | "invites", MessageKey>>;
}

export function validateCreateRoom(input: CreateRoomInput): CreateRoomValidation {
    const name = input.name.trim();
    const errors: Partial<Record<"name" | "invites", MessageKey>> = {};
    if (name.length === 0) errors.name = "rooms.createNameRequired";
    else if (name.length > 64) errors.name = "rooms.createNameTooLong";

    const invites = Array.from(
        new Set(
            input.invitesText
                .split(/[\s,;]+/)
                .map((value) => value.trim())
                .filter((value) => value.length > 0),
        ),
    );
    const invalid = invites.find((value) => !/^@[^:\s]+:[^\s]+$/.test(value));
    if (invalid !== undefined) errors.invites = "rooms.createInviteInvalid";

    return {
        ok: Object.keys(errors).length === 0,
        name,
        invites,
        isPrivate: input.isPrivate,
        errors,
    };
}

export type AttachmentKind = "image" | "file" | "audio" | "video" | "unsupported";

export type OutgoingMediaKind = "m.image" | "m.file" | "m.audio" | "m.video";

export const MAX_ATTACHMENT_BYTES = 200 * 1024 * 1024;
export const MAX_ATTACHMENT_LABEL = "200 MiB";

export function mediaKindForMimetype(mimetype: string): OutgoingMediaKind {
    if (mimetype.startsWith("image/")) return "m.image";
    if (mimetype.startsWith("audio/")) return "m.audio";
    if (mimetype.startsWith("video/")) return "m.video";
    return "m.file";
}

export function attachmentSizeError(size: number): MessageKey | null {
    return size > MAX_ATTACHMENT_BYTES ? "media.tooLarge" : null;
}

export type AttachmentFailureReason = "load" | "decrypt" | "unsupported";

export function attachmentFailureKey(kind: AttachmentKind, reason: AttachmentFailureReason): MessageKey {
    if (reason === "unsupported") return kind === "video" ? "media.videoUnsupported" : "media.unsupported";
    if (reason === "decrypt") return "media.decryptFailed";
    return "media.loadFailed";
}

// attachmentLoadFailureKey maps a rejected fetch/decrypt of an attachment. Codec or
// container unsupported is only decided by the media element's own error event.
export function attachmentLoadFailureKey(kind: AttachmentKind, decryptionFailed: boolean): MessageKey {
    return attachmentFailureKey(kind, decryptionFailed ? "decrypt" : "load");
}

export interface AttachmentPresentation {
    kind: AttachmentKind;
    filename: string;
    mxcUrl?: string;
    mimetype?: string;
    size?: number;
    encryptedFile?: {
        url: string;
        key: {
            kty: string;
            k: string;
            alg?: string;
            key_ops?: string[];
            ext?: boolean;
        };
        iv: string;
        hashes: Record<string, string>;
        v: string;
    };
}

export function presentAttachment(content: {
    msgtype?: unknown;
    body?: unknown;
    filename?: unknown;
    url?: unknown;
    info?: unknown;
    file?: unknown;
}, fallbackFilename: string): AttachmentPresentation | null {
    if (
        content.msgtype !== "m.image" &&
        content.msgtype !== "m.file" &&
        content.msgtype !== "m.audio" &&
        content.msgtype !== "m.video"
    ) {
        return null;
    }
    const filename =
        typeof content.filename === "string"
            ? content.filename
            : typeof content.body === "string"
              ? content.body
              : fallbackFilename;
    const info =
        typeof content.info === "object" && content.info !== null
            ? (content.info as Record<string, unknown>)
            : {};
    const file =
        typeof content.file === "object" && content.file !== null
            ? (content.file as Record<string, unknown>)
            : undefined;
    const keyObject =
        file !== undefined && typeof file["key"] === "object" && file["key"] !== null
            ? (file["key"] as Record<string, unknown>)
            : undefined;
    const keyValue = keyObject?.["k"];
    const ktyValue = keyObject?.["kty"];
    const encryptedFile =
        file !== undefined &&
        typeof file["url"] === "string" &&
        typeof file["iv"] === "string" &&
        typeof file["v"] === "string" &&
        typeof file["hashes"] === "object" &&
        file["hashes"] !== null &&
        typeof keyValue === "string" &&
        typeof ktyValue === "string"
            ? {
                  url: file["url"],
                  key: {
                      kty: ktyValue,
                      k: keyValue,
                      ...(typeof keyObject?.["alg"] === "string" ? { alg: keyObject["alg"] } : {}),
                      ...(Array.isArray(keyObject?.["key_ops"])
                          ? { key_ops: keyObject["key_ops"] as string[] }
                          : {}),
                      ...(typeof keyObject?.["ext"] === "boolean" ? { ext: keyObject["ext"] } : {}),
                  },
                  iv: file["iv"],
                  hashes: file["hashes"] as Record<string, string>,
                  v: file["v"],
              }
            : undefined;

    return {
        kind: content.msgtype === "m.image" ? "image" : content.msgtype === "m.audio" ? "audio" : content.msgtype === "m.video" ? "video" : "file",
        filename,
        ...(typeof content.url === "string" ? { mxcUrl: content.url } : {}),
        ...(typeof info["mimetype"] === "string" ? { mimetype: info["mimetype"] } : {}),
        ...(typeof info["size"] === "number" ? { size: info["size"] } : {}),
        ...(encryptedFile === undefined ? {} : { encryptedFile }),
    };
}
