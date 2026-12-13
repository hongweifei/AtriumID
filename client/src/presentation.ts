import type { Locale } from "./i18n";

const RAW_IDENTIFIER = /^[!#@$+][^:\s]+:\S+$/;

export function isRawIdentifier(value: string): boolean {
    return RAW_IDENTIFIER.test(value.trim());
}

export function sanitizeDisplayName(value: string | null | undefined, fallback: string): string {
    const trimmed = value?.trim() ?? "";
    if (trimmed.length === 0 || isRawIdentifier(trimmed)) return fallback;
    return trimmed;
}

export function readableTextOn(hexColor: string): "#000000" | "#FFFFFF" {
    const value = hexColor.replace("#", "");
    const channel = (offset: number): number => {
        const part = Number.parseInt(value.slice(offset, offset + 2), 16) / 255;
        return part <= 0.04045 ? part / 12.92 : ((part + 0.055) / 1.055) ** 2.4;
    };
    const luminance = 0.2126 * channel(0) + 0.7152 * channel(2) + 0.0722 * channel(4);
    const contrastWithBlack = (luminance + 0.05) / 0.05;
    const contrastWithWhite = 1.05 / (luminance + 0.05);
    return contrastWithBlack >= contrastWithWhite ? "#000000" : "#FFFFFF";
}

export function formatTimestamp(timestampMs: number, locale: Locale, nowMs = Date.now()): string {
    const date = new Date(timestampMs);
    const sameDay = new Date(nowMs).toDateString() === date.toDateString();
    return new Intl.DateTimeFormat(locale, {
        ...(sameDay ? {} : { year: "numeric", month: "short", day: "numeric" }),
        hour: "2-digit",
        minute: "2-digit",
        hour12: false,
    }).format(date);
}

export function formatUnreadCount(count: number): string {
    return count > 99 ? "99+" : String(count);
}

export type MessageKind = "text" | "notice" | "emote" | "unsupported";

export interface MessagePresentation {
    kind: MessageKind;
    body: string;
}

export function presentMessageContent(
    content: { msgtype?: unknown; body?: unknown },
    unsupportedLabel: string,
): MessagePresentation {
    if (typeof content.body !== "string") {
        return { kind: "unsupported", body: unsupportedLabel };
    }
    switch (content.msgtype) {
        case "m.text":
            return { kind: "text", body: content.body };
        case "m.notice":
            return { kind: "notice", body: content.body };
        case "m.emote":
            return { kind: "emote", body: content.body };
        default:
            return { kind: "unsupported", body: unsupportedLabel };
    }
}

export interface RoomSummary {
    id: string;
    name: string;
    isSpace: boolean;
    isInvite: boolean;
    unread: number;
    highlight: number;
    encrypted: boolean;
    lastActivity: number;
}

export interface RoomGroups {
    invites: RoomSummary[];
    spaces: RoomSummary[];
    conversations: RoomSummary[];
}

function byActivityThenName(a: RoomSummary, b: RoomSummary): number {
    if (a.lastActivity !== b.lastActivity) return b.lastActivity - a.lastActivity;
    return a.name.localeCompare(b.name);
}

export function groupRooms(rooms: RoomSummary[], query: string): RoomGroups {
    const needle = query.trim().toLocaleLowerCase();
    const visible = rooms.filter((room) => needle.length === 0 || room.name.toLocaleLowerCase().includes(needle));
    return {
        invites: visible.filter((room) => room.isInvite).sort(byActivityThenName),
        spaces: visible.filter((room) => !room.isInvite && room.isSpace).sort(byActivityThenName),
        conversations: visible.filter((room) => !room.isInvite && !room.isSpace).sort(byActivityThenName),
    };
}

export function hasVisibleRooms(groups: RoomGroups): boolean {
    return groups.invites.length > 0 || groups.spaces.length > 0 || groups.conversations.length > 0;
}
