import { describe, expect, it } from "vitest";
import {
    formatTimestamp,
    formatUnreadCount,
    groupRooms,
    hasVisibleRooms,
    isRawIdentifier,
    presentMessageContent,
    readableTextOn,
    sanitizeDisplayName,
    type RoomSummary,
} from "../src/presentation";

function room(overrides: Partial<RoomSummary> & { id: string; name: string }): RoomSummary {
    return {
        isSpace: false,
        isInvite: false,
        unread: 0,
        highlight: 0,
        encrypted: false,
        lastActivity: 0,
        ...overrides,
    };
}

describe("display names", () => {
    it("detects raw Matrix identifiers so they never reach the UI", () => {
        expect(isRawIdentifier("@alice:example.com")).toBe(true);
        expect(isRawIdentifier("!abcdef:example.com")).toBe(true);
        expect(isRawIdentifier("#team:example.com")).toBe(true);
        expect(isRawIdentifier("组织公告")).toBe(false);
        expect(isRawIdentifier("Alice: hello")).toBe(false);
    });

    it("falls back for empty or raw identifiers", () => {
        expect(sanitizeDisplayName("@alice:example.com", "未命名会话")).toBe("未命名会话");
        expect(sanitizeDisplayName("  ", "未命名会话")).toBe("未命名会话");
        expect(sanitizeDisplayName(" 产品组 ", "未命名会话")).toBe("产品组");
    });
});

describe("room grouping", () => {
    const rooms = [
        room({ id: "!a", name: "Beta", lastActivity: 10 }),
        room({ id: "!b", name: "Alpha", lastActivity: 20 }),
        room({ id: "!c", name: "设计空间", isSpace: true, lastActivity: 5 }),
        room({ id: "!d", name: "邀请我", isInvite: true, lastActivity: 7 }),
        room({ id: "!e", name: "Gamma", lastActivity: 1 }),
    ];

    it("separates invitations, spaces, and conversations, newest first", () => {
        const groups = groupRooms(rooms, "");
        expect(groups.invites.map((item) => item.id)).toEqual(["!d"]);
        expect(groups.spaces.map((item) => item.id)).toEqual(["!c"]);
        expect(groups.conversations.map((item) => item.id)).toEqual(["!b", "!a", "!e"]);
        expect(hasVisibleRooms(groups)).toBe(true);
    });

    it("filters by display name without mutating the input", () => {
        const groups = groupRooms(rooms, "alpha");
        expect(groups.conversations.map((item) => item.id)).toEqual(["!b"]);
        expect(rooms).toHaveLength(5);
        expect(hasVisibleRooms(groupRooms(rooms, "missing"))).toBe(false);
    });

    it("never lists an invited room twice", () => {
        const groups = groupRooms([room({ id: "!x", name: "Same", isInvite: true, isSpace: true })], "");
        expect(groups.invites).toHaveLength(1);
        expect(groups.spaces).toHaveLength(0);
        expect(groups.conversations).toHaveLength(0);
    });
});

describe("message presentation", () => {
    it("renders supported text message types", () => {
        expect(presentMessageContent({ msgtype: "m.text", body: "你好" }, "unsupported")).toEqual({
            kind: "text",
            body: "你好",
        });
        expect(presentMessageContent({ msgtype: "m.notice", body: "通知" }, "unsupported").kind).toBe("notice");
        expect(presentMessageContent({ msgtype: "m.emote", body: "挥手" }, "unsupported").kind).toBe("emote");
    });

    it("falls back for unknown or malformed content instead of leaking ciphertext", () => {
        expect(presentMessageContent({ msgtype: "m.image", body: "x.png" }, "unsupported")).toEqual({
            kind: "unsupported",
            body: "unsupported",
        });
        expect(presentMessageContent({ msgtype: "m.text" }, "unsupported")).toEqual({
            kind: "unsupported",
            body: "unsupported",
        });
    });
});

describe("formatting", () => {
    it("caps unread counters", () => {
        expect(formatUnreadCount(0)).toBe("0");
        expect(formatUnreadCount(99)).toBe("99");
        expect(formatUnreadCount(120)).toBe("99+");
    });

    it("chooses a readable foreground for the brand color", () => {
        expect(readableTextOn("#FFFFFF")).toBe("#000000");
        expect(readableTextOn("#000000")).toBe("#FFFFFF");
        expect(readableTextOn("#2563EB")).toBe("#FFFFFF");
        expect(readableTextOn("#FDE047")).toBe("#000000");
    });

    it("formats same-day timestamps as time and older ones with a date", () => {
        const timestamp = new Date(2026, 0, 2, 14, 30).getTime();
        expect(formatTimestamp(timestamp, "zh-CN", new Date(2026, 0, 2, 16, 0).getTime())).toBe("14:30");
        expect(formatTimestamp(timestamp, "en-US", new Date(2026, 0, 2, 16, 0).getTime())).toBe("14:30");
        const older = formatTimestamp(timestamp, "en-US", new Date(2026, 1, 5, 16, 0).getTime());
        expect(older).not.toBe("14:30");
        expect(older).toContain("14:30");
    });
});
