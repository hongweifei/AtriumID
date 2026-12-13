import { Attachment, EncryptedAttachment } from "@matrix-org/matrix-sdk-crypto-wasm";
import type { MatrixClient } from "matrix-js-sdk";
import type { AttachmentPresentation } from "../security";

function toArrayBuffer(bytes: Uint8Array): ArrayBuffer {
    const copy = new Uint8Array(bytes.length);
    copy.set(bytes);
    return copy.buffer;
}

export class MediaDecryptionError extends Error {
    public constructor() {
        super("media decryption failed");
        this.name = "MediaDecryptionError";
    }
}

export interface OutgoingMediaContent {
    msgtype: "m.image" | "m.file" | "m.audio";
    body: string;
    filename: string;
    url: string;
    info: { mimetype: string; size: number };
    file?: {
        url: string;
        key: { alg: string; key_ops: string[]; kty: string; k: string; ext: boolean };
        iv: string;
        hashes: Record<string, string>;
        v: string;
    };
}

function mediaMimetype(attachment: AttachmentPresentation, fallback: string): string {
    return attachment.mimetype ?? fallback;
}

async function authenticatedMediaUrl(client: MatrixClient, mxcUrl: string): Promise<string> {
    const url = client.mxcUrlToHttp(mxcUrl, undefined, undefined, "scale", false, true, true);
    if (url === null || url.length === 0) throw new Error("unavailable media URL");
    return url;
}

async function fetchMediaBytes(client: MatrixClient, mxcUrl: string): Promise<Uint8Array> {
    const url = await authenticatedMediaUrl(client, mxcUrl);
    const token = client.getAccessToken();
    const response = await fetch(url, {
        credentials: "omit",
        headers: token === null ? {} : { Authorization: `Bearer ${token}` },
    });
    if (!response.ok) throw new Error(`media download failed: ${response.status}`);
    return new Uint8Array(await response.arrayBuffer());
}

export async function loadAttachment(
    client: MatrixClient,
    attachment: AttachmentPresentation,
): Promise<{ blob: Blob; mimetype: string }> {
    if (attachment.encryptedFile === undefined) {
        if (attachment.mxcUrl === undefined) throw new Error("missing media URL");
        const bytes = await fetchMediaBytes(client, attachment.mxcUrl);
        return {
            blob: new Blob([toArrayBuffer(bytes)], { type: mediaMimetype(attachment, "application/octet-stream") }),
            mimetype: mediaMimetype(attachment, "application/octet-stream"),
        };
    }
    const encrypted = attachment.encryptedFile;
    const encryptedBytes = await fetchMediaBytes(client, encrypted.url);
    const info = JSON.stringify({ key: encrypted.key, iv: encrypted.iv, hashes: encrypted.hashes, v: encrypted.v });
    let wrapper: EncryptedAttachment;
    try {
        wrapper = new EncryptedAttachment(encryptedBytes, info);
    } catch {
        throw new MediaDecryptionError();
    }
    try {
        const clear = Attachment.decrypt(wrapper);
        return {
            blob: new Blob([toArrayBuffer(clear)], { type: mediaMimetype(attachment, "application/octet-stream") }),
            mimetype: mediaMimetype(attachment, "application/octet-stream"),
        };
    } catch {
        throw new MediaDecryptionError();
    } finally {
        wrapper.free();
    }
}

function attachmentMimetype(file: File, kind: OutgoingMediaContent["msgtype"]): string {
    if (file.type.length > 0) return file.type;
    if (kind === "m.image") return "image/*";
    if (kind === "m.audio") return "audio/*";
    return "application/octet-stream";
}

function messageKind(mimetype: string): OutgoingMediaContent["msgtype"] {
    if (mimetype.startsWith("image/")) return "m.image";
    if (mimetype.startsWith("audio/")) return "m.audio";
    return "m.file";
}

export async function uploadAttachment(
    client: MatrixClient,
    file: File,
    encrypt: boolean,
): Promise<OutgoingMediaContent> {
    const kind = messageKind(attachmentMimetype(file, "m.file"));
    if (!encrypt) {
        const upload = await client.uploadContent(file, {
            name: file.name,
            type: attachmentMimetype(file, kind),
        });
        return {
            msgtype: kind,
            body: file.name,
            filename: file.name,
            url: upload.content_uri,
            info: { mimetype: attachmentMimetype(file, kind), size: file.size },
        };
    }

    const clear = new Uint8Array(await file.arrayBuffer());
    const encrypted = Attachment.encrypt(clear);
    try {
        const info = encrypted.mediaEncryptionInfo;
        if (info === undefined) throw new Error("missing media encryption info");
        const upload = await client.uploadContent(new Blob([toArrayBuffer(encrypted.encryptedData)]), {
            type: "application/octet-stream",
            includeFilename: false,
        });
        const parsed = JSON.parse(info) as OutgoingMediaContent["file"];
        if (parsed === undefined) throw new Error("invalid media encryption info");
        return {
            msgtype: kind,
            body: file.name,
            filename: file.name,
            url: upload.content_uri,
            info: { mimetype: attachmentMimetype(file, kind), size: file.size },
            file: { ...parsed, url: upload.content_uri },
        };
    } finally {
        encrypted.free();
    }
}
