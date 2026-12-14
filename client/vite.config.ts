import { defineConfig, loadEnv, type ProxyOptions } from "vite";

const DEFAULT_MATRIX_URL = "http://127.0.0.1:8008";

// Paths served by Synapse/MAS behind the same origin as the client in a
// production-like deployment. `ATRIUM_DEV_MATRIX_URL` decides where they go.
const MATRIX_PROXY_PATHS = [
    "/_matrix",
    "/.well-known/openid-configuration",
    "/jwks.json",
    "/userinfo",
    "/token",
    "/introspect",
    "/revoke",
    "/authorize",
    "/login",
    "/logout",
    "/consent",
    "/register",
    "/recover",
    "/forgot-password",
    "/reset-password",
    "/verify-email",
    "/upstream",
    "/self-service",
    "/account",
];

export function resolveMatrixDevUrl(env: Record<string, string>): string {
    const configured = env["ATRIUM_DEV_MATRIX_URL"]?.trim();
    if (configured === undefined || configured.length === 0) return DEFAULT_MATRIX_URL;
    const parsed = new URL(configured);
    if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
        throw new Error(`ATRIUM_DEV_MATRIX_URL must be an http(s) URL, received: ${configured}`);
    }
    return parsed.href.replace(/\/+$/, "");
}

function matrixProxy(target: string): Record<string, ProxyOptions> {
    return Object.fromEntries(
        MATRIX_PROXY_PATHS.map((path) => [
            path,
            {
                target,
                changeOrigin: true,
                // Development targets may use a local TLS certificate.
                secure: false,
                ws: path === "/_matrix",
            },
        ]),
    );
}

export default defineConfig(({ mode }) => {
    const env = loadEnv(mode, ".", "");
    const target = resolveMatrixDevUrl(env);
    const proxy = matrixProxy(target);

    return {
        base: "./",
        server: {
            host: "127.0.0.1",
            port: 5173,
            strictPort: false,
            proxy,
        },
        preview: {
            host: "127.0.0.1",
            port: 4173,
            strictPort: false,
            proxy,
        },
        build: {
            target: "es2022",
            sourcemap: false,
            cssCodeSplit: true,
            chunkSizeWarningLimit: 1_400,
            rollupOptions: {
                output: {
                    codeSplitting: {
                        groups: [
                            {
                                name: "matrix-vendor",
                                test: /node_modules[\\/](?:matrix-js-sdk|matrix-events-sdk|matrix-widget-api|@matrix-org[\\/]matrix-sdk-crypto-wasm)[\\/]/,
                            },
                        ],
                    },
                },
            },
        },
    };
});
