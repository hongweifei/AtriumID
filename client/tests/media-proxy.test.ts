import {
    buildUpstreamMediaUrl,
    forwardedRequestHeaders,
    isAllowedTargetUrl,
    isValidRange,
    normalizeHomeserverUrl,
    parseMxcUri,
} from "../public/media-worker.js";
import { describe, expect, it } from "vitest";
import { isMxcMediaUrl, mediaPlaybackMode, mediaProxySrc } from "../src/media-proxy";

const HOMESERVER = "https://matrix.example.com";
const MXC = "mxc://example.com/media-1";
const BASE_DEPLOY = "https://matrix.example.com/deploy/";
const BASE_ROOT = "https://matrix.example.com/";

describe("media proxy URL construction", () => {
    it("validates mxc URLs and builds a same-origin proxy URL without tokens", () => {
        expect(isMxcMediaUrl(MXC)).toBe(true);
        expect(isMxcMediaUrl("https://example.com/media")).toBe(false);
        expect(isMxcMediaUrl("mxc://")).toBe(false);
        const src = mediaProxySrc(BASE_DEPLOY, MXC);
        expect(src).toBe(`/deploy/media?url=${encodeURIComponent(MXC)}`);
        expect(src).not.toContain("access_token");
        expect(src).not.toContain("Bearer");
        expect(mediaProxySrc(BASE_DEPLOY, "mxc://bad host/x")).toBeNull();
        expect(mediaProxySrc(BASE_ROOT, MXC)).toBe(`/media?url=${encodeURIComponent(MXC)}`);
        expect(mediaProxySrc("https://matrix.example.com/client/index.html", MXC)).toBe(
            `/client/media?url=${encodeURIComponent(MXC)}`,
        );
    });

    it("only builds upstream URLs on the configured homeserver origin", () => {
        const target = buildUpstreamMediaUrl(HOMESERVER, MXC);
        expect(target?.origin).toBe(HOMESERVER);
        expect(target?.pathname).toBe("/_matrix/client/v1/media/download/example.com/media-1");
        expect(isAllowedTargetUrl(target, HOMESERVER)).toBe(true);
        expect(isAllowedTargetUrl(new URL("https://evil.example/_matrix/media/v3/download/a/b"), HOMESERVER)).toBe(
            false,
        );
        expect(buildUpstreamMediaUrl("javascript:alert(1)", MXC)).toBeNull();
        expect(buildUpstreamMediaUrl(HOMESERVER, "mxc://evil.example/../../etc")).toBeNull();
        expect(normalizeHomeserverUrl("https://user:pass@example.com")).toBeNull();
    });

    it("parses server names with ports and rejects malformed mxc parts", () => {
        expect(parseMxcUri("mxc://matrix.example.com:8448/abc_DEF-1")).toEqual({
            serverName: "matrix.example.com:8448",
            mediaId: "abc_DEF-1",
        });
        expect(parseMxcUri("mxc://example.com/a/b")).toBeNull();
        expect(parseMxcUri(null)).toBeNull();
    });
});

describe("media proxy request forwarding", () => {
    it("accepts bounded byte ranges and forwards only allowlisted headers", () => {
        expect(isValidRange("bytes=0-1023")).toBe(true);
        expect(isValidRange("bytes=100-,200-300")).toBe(true);
        expect(isValidRange("bytes=-500")).toBe(true);
        expect(isValidRange("bytes=abc")).toBe(false);
        expect(isValidRange("bytes=0-1\r\nX-Injected: 1")).toBe(false);
        expect(isValidRange(null)).toBe(false);

        const request = new Request("https://matrix.example.com/deploy/media?url=x", {
            headers: {
                Range: "bytes=0-1023",
                "If-Range": '"etag"',
                Accept: "video/*",
                Cookie: "secret=1",
                Authorization: "Bearer client-token",
            },
        });
        const forwarded = forwardedRequestHeaders(request);
        expect(forwarded.get("range")).toBe("bytes=0-1023");
        expect(forwarded.get("if-range")).toBe('"etag"');
        expect(forwarded.get("accept")).toBe("video/*");
        expect(forwarded.get("cookie")).toBeNull();
        expect(forwarded.get("authorization")).toBeNull();
    });

    it("ignores an invalid Range instead of forwarding it", () => {
        const request = new Request("https://matrix.example.com/deploy/media?url=x", {
            headers: { Range: "bytes=abc" },
        });
        expect(forwardedRequestHeaders(request).get("range")).toBeNull();
    });
});

describe("media playback fallback", () => {
    it("uses the proxy only for unencrypted audio/video when the worker is ready", () => {
        expect(mediaPlaybackMode("video", false, true)).toBe("proxy");
        expect(mediaPlaybackMode("audio", false, true)).toBe("proxy");
        expect(mediaPlaybackMode("video", false, false)).toBe("blob");
        expect(mediaPlaybackMode("video", true, true)).toBe("blob");
        expect(mediaPlaybackMode("audio", true, true)).toBe("blob");
        expect(mediaPlaybackMode("image", false, true)).toBe("blob");
        expect(mediaPlaybackMode("file", false, true)).toBe("blob");
    });
});
