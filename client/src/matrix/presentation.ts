import { EventType, KnownMembership, NotificationCountType, type MatrixEvent, type Room } from "matrix-js-sdk";
import type { Translator } from "../i18n";
import {
    formatTimestamp,
    presentMessageContent,
    sanitizeDisplayName,
    type MessageKind,
    type RoomSummary,
} from "../presentation";
import { presentAttachment, type AttachmentPresentation } from "../security";

export function summarizeRoom(room: Room, t: Translator): RoomSummary {
    const membership = room.getMyMembership();
    const memberName = room.getAvatarFallbackMember()?.name;
    const fallback = sanitizeDisplayName(memberName, t.t("rooms.untitled"));
    return {
        id: room.roomId,
        name: sanitizeDisplayName(room.name, fallback),
        isSpace: room.isSpaceRoom(),
        isInvite: membership === KnownMembership.Invite,
        unread: room.getUnreadNotificationCount(NotificationCountType.Total),
        highlight: room.getUnreadNotificationCount(NotificationCountType.Highlight),
        encrypted: room.hasEncryptionStateEvent(),
        lastActivity: room.getLastActiveTimestamp(),
    };
}

export function isInvitation(room: Room): boolean {
    return room.getMyMembership() === KnownMembership.Invite;
}

export type TimelineItemKind = MessageKind | "undecryptable" | "decrypting" | "redacted";

export interface TimelineItem {
    id: string;
    sender: string;
    time: string;
    timestamp: number;
    body: string;
    kind: TimelineItemKind;
    own: boolean;
    attachment?: AttachmentPresentation;
}

function senderName(room: Room, event: MatrixEvent, fallback: string): string {
    const senderId = event.getSender();
    const memberName = senderId === undefined ? undefined : room.getMember(senderId)?.name;
    return sanitizeDisplayName(event.sender?.name ?? memberName, fallback);
}

export function presentTimeline(room: Room, myUserId: string | null, t: Translator): TimelineItem[] {
    const events = room.getLiveTimeline().getEvents();
    const items: TimelineItem[] = [];
    events.forEach((event, index) => {
        const type = event.getType();
        const wireType = event.getWireType();
        if (type !== EventType.RoomMessage && wireType !== EventType.RoomMessageEncrypted) return;

        const timestamp = event.getTs();
        const base = {
            id: event.getId() ?? `${timestamp}-${index}`,
            sender: senderName(room, event, t.t("account.unnamed")),
            time: formatTimestamp(timestamp, t.locale),
            timestamp,
            own: myUserId !== null && event.getSender() === myUserId,
        };

        if (event.isRedacted()) {
            items.push({ ...base, kind: "redacted", body: t.t("room.messageRedacted") });
            return;
        }
        if (event.isDecryptionFailure()) {
            items.push({ ...base, kind: "undecryptable", body: t.t("room.messageUndecryptable") });
            return;
        }
        if (event.isBeingDecrypted() || (event.isEncrypted() && event.getClearContent() === null)) {
            items.push({ ...base, kind: "decrypting", body: t.t("room.messageDecrypting") });
            return;
        }
        const content = event.getContent();
        const attachment = presentAttachment(content, t.t("media.attachment"));
        if (attachment !== null) {
            if (attachment.kind === "video") {
                items.push({ ...base, kind: "unsupported", body: t.t("media.unsupported") });
            } else {
                items.push({
                    ...base,
                    kind: "text",
                    body: attachment.filename,
                    attachment,
                });
            }
            return;
        }
        const presented = presentMessageContent(content, t.t("room.messageUnsupported"));
        items.push({ ...base, kind: presented.kind, body: presented.body });
    });
    return items;
}
