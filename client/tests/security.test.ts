import { MatrixError } from "matrix-js-sdk";
import { encodeRecoveryKey } from "matrix-js-sdk/lib/crypto-api/recovery-key.js";
import { describe, expect, it } from "vitest";
import {
    attachmentFailureKey,
    attachmentLoadFailureKey,
    attachmentSizeError,
    backupErrorMessageKey,
    MAX_ATTACHMENT_BYTES,
    mediaKindForMimetype,
    presentAttachment,
    RecoveryKeyError,
    reduceVerificationState,
    validateCreateRoom,
    validateRecoveryKey,
    type VerificationUiState,
} from "../src/security";

const idle: VerificationUiState = { status: "idle" };

describe("device verification state machine", () => {
    it("walks request → SAS → confirm → done", () => {
        let state = reduceVerificationState(idle, { type: "request", deviceId: "D", deviceName: "Phone" });
        expect(state.status).toBe("requesting");
        state = reduceVerificationState(state, { type: "accepted" });
        expect(state.status).toBe("waiting");
        state = reduceVerificationState(state, {
            type: "sas",
            sas: { decimal: [1, 2, 3], emoji: [{ emoji: "🐱", name: "cat" }] },
        });
        expect(state.status).toBe("showing-sas");
        expect(state.sas?.decimal).toEqual([1, 2, 3]);
        state = reduceVerificationState(state, { type: "confirming" });
        expect(state.status).toBe("confirming");
        state = reduceVerificationState(state, { type: "done" });
        expect(state).toEqual({ status: "done", deviceId: "D", deviceName: "Phone" });
    });

    it("models cancellation, timeout, errors and reset without trusting a device", () => {
        const requested = reduceVerificationState(idle, { type: "incoming", deviceId: "D" });
        expect(reduceVerificationState(requested, { type: "cancelled" }).status).toBe("cancelled");
        expect(reduceVerificationState(requested, { type: "timeout" }).status).toBe("timeout");
        expect(reduceVerificationState(requested, { type: "error", error: "security.error" }).error).toBe(
            "security.error",
        );
        expect(reduceVerificationState(requested, { type: "reset" })).toEqual(idle);
    });
});

describe("recovery key validation", () => {
    it("accepts an officially encoded recovery key and rejects malformed input", () => {
        const valid = encodeRecoveryKey(new Uint8Array(32).fill(7));
        expect(valid).toBeDefined();
        expect(validateRecoveryKey(valid!)).toHaveLength(32);
        expect(() => validateRecoveryKey("not-a-key")).toThrow(RecoveryKeyError);
        expect(() => validateRecoveryKey("   ")).toThrow(RecoveryKeyError);
    });

    it("maps recovery failures to actionable UI messages", () => {
        expect(backupErrorMessageKey(new RecoveryKeyError("invalid"))).toBe("security.invalidRecoveryKey");
        expect(backupErrorMessageKey(new RecoveryKeyError("missing-backup"))).toBe("security.noBackup");
        expect(backupErrorMessageKey(new RecoveryKeyError("wrong-key"))).toBe("security.wrongKey");
        expect(backupErrorMessageKey(new MatrixError({ errcode: "M_FORBIDDEN", error: "no" }))).toBe(
            "security.wrongKey",
        );
        expect(backupErrorMessageKey(new MatrixError({ errcode: "M_NOT_FOUND", error: "no" }))).toBe(
            "security.noBackup",
        );
        expect(backupErrorMessageKey(new Error("network"))).toBe("security.restoreFailed");
    });
});

describe("attachment presentation", () => {
    it("recognizes image, file and audio attachments without exposing ciphertext", () => {
        const image = presentAttachment(
            { msgtype: "m.image", body: "cat.png", url: "mxc://example/cat", info: { mimetype: "image/png", size: 3 } },
            "Attachment",
        );
        expect(image).toMatchObject({
            kind: "image",
            filename: "cat.png",
            mxcUrl: "mxc://example/cat",
            mimetype: "image/png",
            size: 3,
        });
        expect(
            presentAttachment(
                { msgtype: "m.audio", body: "voice.ogg", url: "mxc://example/voice", info: { mimetype: "audio/ogg" } },
                "Attachment",
            )?.kind,
        ).toBe("audio");
        const video = presentAttachment(
            {
                msgtype: "m.video",
                body: "clip.mp4",
                url: "mxc://example/clip",
                info: { mimetype: "video/mp4", size: 42 },
            },
            "Attachment",
        );
        expect(video).toMatchObject({ kind: "video", filename: "clip.mp4", mimetype: "video/mp4", size: 42 });
        expect(presentAttachment({ msgtype: "m.text", body: "hello" }, "Attachment")).toBeNull();
    });

    it("extracts encrypted file metadata for official decryption", () => {
        const attachment = presentAttachment(
            {
                msgtype: "m.file",
                body: "report.pdf",
                file: {
                    url: "mxc://example/report",
                    key: { alg: "A256CTR", key_ops: ["encrypt"], kty: "oct", k: "secret", ext: true },
                    iv: "iv",
                    hashes: { sha256: "hash" },
                    v: "v2",
                },
                info: { mimetype: "application/pdf", size: 123 },
            },
            "Attachment",
        );
        expect(attachment?.encryptedFile).toEqual({
            url: "mxc://example/report",
            key: { alg: "A256CTR", key_ops: ["encrypt"], kty: "oct", k: "secret", ext: true },
            iv: "iv",
            hashes: { sha256: "hash" },
            v: "v2",
        });
        expect(attachment?.mxcUrl).toBeUndefined();
    });

    it("presents encrypted videos through the same decryption path", () => {
        const video = presentAttachment(
            {
                msgtype: "m.video",
                body: "encrypted.mp4",
                file: {
                    url: "mxc://example/encrypted",
                    key: { alg: "A256CTR", key_ops: ["encrypt"], kty: "oct", k: "secret", ext: true },
                    iv: "iv",
                    hashes: { sha256: "hash" },
                    v: "v2",
                },
                info: { mimetype: "video/webm", size: 99 },
            },
            "Attachment",
        );
        expect(video?.kind).toBe("video");
        expect(video?.encryptedFile?.url).toBe("mxc://example/encrypted");
        expect(video?.mxcUrl).toBeUndefined();
    });

    it("maps video MIME types and video failures to explicit states", () => {
        expect(mediaKindForMimetype("video/mp4")).toBe("m.video");
        expect(mediaKindForMimetype("image/png")).toBe("m.image");
        expect(mediaKindForMimetype("audio/ogg")).toBe("m.audio");
        expect(mediaKindForMimetype("application/pdf")).toBe("m.file");
        expect(attachmentFailureKey("video", "unsupported")).toBe("media.videoUnsupported");
        expect(attachmentFailureKey("video", "load")).toBe("media.loadFailed");
        expect(attachmentFailureKey("video", "decrypt")).toBe("media.decryptFailed");
        expect(attachmentLoadFailureKey("video", false)).toBe("media.loadFailed");
        expect(attachmentLoadFailureKey("video", true)).toBe("media.decryptFailed");
        expect(attachmentLoadFailureKey("audio", false)).toBe("media.loadFailed");
        expect(attachmentFailureKey("image", "decrypt")).toBe("media.decryptFailed");
        expect(attachmentFailureKey("file", "load")).toBe("media.loadFailed");
    });

    it("rejects oversized attachments before upload", () => {
        expect(attachmentSizeError(MAX_ATTACHMENT_BYTES)).toBeNull();
        expect(attachmentSizeError(MAX_ATTACHMENT_BYTES + 1)).toBe("media.tooLarge");
    });
});

describe("room creation form", () => {
    it("requires a bounded name and valid organization account identifiers", () => {
        expect(validateCreateRoom({ name: "", invitesText: "", isPrivate: true }).errors.name).toBe(
            "rooms.createNameRequired",
        );
        expect(validateCreateRoom({ name: "x".repeat(65), invitesText: "", isPrivate: true }).errors.name).toBe(
            "rooms.createNameTooLong",
        );
        expect(
            validateCreateRoom({ name: "Room", invitesText: "@alice:example.com, bob", isPrivate: true }).errors.invites,
        ).toBe("rooms.createInviteInvalid");
    });

    it("deduplicates valid identifiers and keeps private visibility", () => {
        const validation = validateCreateRoom({
            name: "  Project  ",
            invitesText: "@alice:example.com, @alice:example.com @bob:example.com",
            isPrivate: true,
        });
        expect(validation.ok).toBe(true);
        expect(validation.name).toBe("Project");
        expect(validation.invites).toEqual(["@alice:example.com", "@bob:example.com"]);
        expect(validation.isPrivate).toBe(true);
    });
});
