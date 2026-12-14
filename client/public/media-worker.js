// Atrium media range proxy. This worker forwards authenticated Matrix media
// requests and never caches media bodies. It is not a general-purpose proxy.

const state = {
    token: null,
    homeserverUrl: null,
};

const MXC_PATTERN = /^mxc:\/\/([A-Za-z0-9.-]+(?::[0-9]+)?)\/([A-Za-z0-9_-]+)$/;
const ALLOWED_MEDIA_PATH = /^\/(?:_matrix\/client\/v1\/media\/|_matrix\/media\/)/;
const RANGE_PATTERN = /^bytes=\d*-\d*(?:\s*,\s*\d*-\d*)*$/;
const FORWARDED_REQUEST_HEADERS = ["range", "if-range", "accept", "content-type"];
const FORWARDED_RESPONSE_HEADERS = [
    "content-type",
    "content-length",
    "content-range",
    "accept-ranges",
    "etag",
    "last-modified",
];

export function parseMxcUri(value) {
    if (typeof value !== "string") return null;
    const match = MXC_PATTERN.exec(value);
    if (match === null) return null;
    return { serverName: match[1], mediaId: match[2] };
}

export function normalizeHomeserverUrl(value) {
    if (typeof value !== "string") return null;
    let parsed;
    try {
        parsed = new URL(value);
    } catch {
        return null;
    }
    if (parsed.protocol !== "https:" && parsed.protocol !== "http:") return null;
    if (!parsed.hostname || parsed.username || parsed.password || parsed.search || parsed.hash) return null;
    return parsed;
}

export function buildUpstreamMediaUrl(homeserverUrl, mxcUrl) {
    const homeserver = normalizeHomeserverUrl(homeserverUrl);
    const mxc = parseMxcUri(mxcUrl);
    if (homeserver === null || mxc === null) return null;
    const target = new URL(
        `/_matrix/client/v1/media/download/${encodeURIComponent(mxc.serverName)}/${encodeURIComponent(mxc.mediaId)}`,
        homeserver,
    );
    if (target.origin !== homeserver.origin) return null;
    if (!ALLOWED_MEDIA_PATH.test(target.pathname)) return null;
    return target;
}

export function isAllowedTargetUrl(target, homeserverUrl) {
    const homeserver = normalizeHomeserverUrl(homeserverUrl);
    if (homeserver === null || !(target instanceof URL)) return false;
    return target.origin === homeserver.origin && ALLOWED_MEDIA_PATH.test(target.pathname);
}

// The worker is packaged next to the document, so its own location decides the
// deployment prefix: it answers the sibling `media` path of whatever URL it was
// served from, and no prefix is hardcoded here.
export function mediaEndpointPath(workerUrl) {
    const directory = new URL(".", workerUrl);
    return new URL("media", directory).pathname;
}

export function isValidRange(value) {
    if (value === null || value === "") return false;
    if (value.length > 200 || /[\r\n]/.test(value)) return false;
    return RANGE_PATTERN.test(value);
}

export function forwardedRequestHeaders(request) {
    const headers = new Headers();
    for (const name of FORWARDED_REQUEST_HEADERS) {
        const value = request.headers.get(name);
        if (value === null || value.length > 512 || /[\r\n]/.test(value)) continue;
        if (name === "range" && !isValidRange(value)) continue;
        headers.set(name, value);
    }
    return headers;
}

function responseHeaders(response) {
    const headers = new Headers();
    for (const name of FORWARDED_RESPONSE_HEADERS) {
        const value = response.headers.get(name);
        if (value !== null) headers.set(name, value);
    }
    headers.set("Cache-Control", "no-store");
    headers.set("X-Content-Type-Options", "nosniff");
    return headers;
}

function configure(event) {
    const source = event.source;
    if (source === null || typeof source.url !== "string") return;
    try {
        if (new URL(source.url).origin !== self.location.origin) return;
    } catch {
        return;
    }
    const data = event.data;
    if (typeof data !== "object" || data === null || data.type !== "configure") return;
    const token = data.token;
    if (token !== null && typeof token !== "string") return;
    const homeserver = normalizeHomeserverUrl(data.homeserverUrl);
    if (homeserver === null) return;
    state.token = token;
    state.homeserverUrl = homeserver.href;
}

async function handleMediaRequest(request, url) {
    if (request.method !== "GET" && request.method !== "HEAD") {
        return new Response("Method not allowed", { status: 405 });
    }
    const mxcUrl = url.searchParams.get("url");
    if (mxcUrl === null) return new Response("Missing media URL", { status: 400 });
    const target = buildUpstreamMediaUrl(state.homeserverUrl, mxcUrl);
    if (target === null || !isAllowedTargetUrl(target, state.homeserverUrl)) {
        return new Response("Forbidden media URL", { status: 403 });
    }
    if (state.token === null || state.token.length === 0) {
        return new Response("Authentication required", { status: 401 });
    }
    const range = request.headers.get("range");
    if (range !== null && !isValidRange(range)) {
        return new Response("Invalid Range header", { status: 400 });
    }

    const headers = forwardedRequestHeaders(request);
    headers.set("Authorization", `Bearer ${state.token}`);
    let upstream;
    try {
        upstream = await fetch(target.href, {
            method: request.method,
            headers,
            redirect: "manual",
            cache: "no-store",
            credentials: "omit",
        });
    } catch {
        return new Response("Media upstream unavailable", { status: 502 });
    }
    if (upstream.status >= 300 && upstream.status < 400) {
        return new Response("Media redirect rejected", { status: 502 });
    }
    const body = request.method === "HEAD" ? null : upstream.body;
    return new Response(body, {
        status: upstream.status,
        statusText: upstream.statusText,
        headers: responseHeaders(upstream),
    });
}

if (
    typeof self !== "undefined" &&
    typeof self.skipWaiting === "function" &&
    typeof self.addEventListener === "function"
) {
    self.addEventListener("install", () => {
        void self.skipWaiting();
    });
    self.addEventListener("activate", (event) => {
        event.waitUntil(self.clients.claim());
    });
    self.addEventListener("message", (event) => {
        configure(event);
    });
    self.addEventListener("fetch", (event) => {
        const url = new URL(event.request.url);
        if (url.origin !== self.location.origin) return;
        if (url.pathname !== mediaEndpointPath(self.location.href)) return;
        event.respondWith(handleMediaRequest(event.request, url));
    });
}
