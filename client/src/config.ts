import type { MessageKey } from "./i18n/catalog";

declare global {
    interface Window {
        ATRIUM_CLIENT_CONFIG?: unknown;
    }
}

export interface ClientConfig {
    homeserverUrl: string;
    brandName: string;
    primaryColor: string;
    logoUri?: string;
    privacyUri?: string;
    termsUri?: string;
}

export type ConfigErrorCode = "missing" | "invalid" | "brandName" | "homeserverUrl" | "primaryColor" | "uri";

const COLOR_PATTERN = /^#[0-9A-Fa-f]{6}$/;

export class ConfigError extends Error {
    public constructor(
        public readonly code: ConfigErrorCode,
        public readonly field?: string,
    ) {
        super(code);
        this.name = "ConfigError";
    }

    public get messageKey(): MessageKey {
        switch (this.code) {
            case "missing":
                return "config.errors.missing";
            case "invalid":
                return "config.errors.invalid";
            case "brandName":
                return "config.errors.brandName";
            case "homeserverUrl":
                return "config.errors.homeserverUrl";
            case "primaryColor":
                return "config.errors.primaryColor";
            case "uri":
                return "config.errors.uri";
        }
    }
}

function readOptionalText(
    raw: Record<string, unknown>,
    field: string,
    required: boolean,
): string | undefined {
    const value = raw[field];
    if (value === undefined || value === null) {
        if (required) throw new ConfigError("invalid", field);
        return undefined;
    }
    if (typeof value !== "string") throw new ConfigError("invalid", field);
    const trimmed = value.trim();
    if (trimmed.length === 0) throw new ConfigError(required ? "brandName" : "uri", field);
    return trimmed;
}

function validateHomeserverUrl(value: unknown, defaultOrigin: string): string {
    if (value === undefined || value === null) {
        return defaultOrigin.replace(/\/+$/, "");
    }
    if (typeof value !== "string" || value.trim().length === 0) {
        throw new ConfigError("homeserverUrl", "homeserverUrl");
    }
    let parsed: URL;
    try {
        parsed = new URL(value.trim());
    } catch {
        throw new ConfigError("homeserverUrl", "homeserverUrl");
    }
    if (parsed.protocol !== "https:" && parsed.protocol !== "http:") {
        throw new ConfigError("homeserverUrl", "homeserverUrl");
    }
    if (!parsed.hostname || parsed.username || parsed.password || parsed.search || parsed.hash) {
        throw new ConfigError("homeserverUrl", "homeserverUrl");
    }
    return parsed.href.replace(/\/+$/, "");
}

function validateUri(value: string | undefined, field: string): string | undefined {
    if (value === undefined) return undefined;
    if (value.startsWith("/") && !value.startsWith("//")) return value;
    let parsed: URL;
    try {
        parsed = new URL(value);
    } catch {
        throw new ConfigError("uri", field);
    }
    if (parsed.protocol !== "https:" || !parsed.hostname) {
        throw new ConfigError("uri", field);
    }
    return parsed.href;
}

export function validateConfig(raw: unknown, defaultOrigin: string): ClientConfig {
    if (typeof raw !== "object" || raw === null || Array.isArray(raw)) throw new ConfigError("invalid");
    const source = raw as Record<string, unknown>;

    const brandName = readOptionalText(source, "brandName", true) ?? "";
    const primaryColor = readOptionalText(source, "primaryColor", false) ?? "#2563eb";
    if (!COLOR_PATTERN.test(primaryColor)) throw new ConfigError("primaryColor", "primaryColor");

    const logoUri = validateUri(readOptionalText(source, "logoUri", false), "logoUri");
    const privacyUri = validateUri(readOptionalText(source, "privacyUri", false), "privacyUri");
    const termsUri = validateUri(readOptionalText(source, "termsUri", false), "termsUri");

    return {
        homeserverUrl: validateHomeserverUrl(source["homeserverUrl"], defaultOrigin),
        brandName,
        primaryColor: primaryColor.toUpperCase(),
        ...(logoUri === undefined ? {} : { logoUri }),
        ...(privacyUri === undefined ? {} : { privacyUri }),
        ...(termsUri === undefined ? {} : { termsUri }),
    };
}

export function readWindowConfig(value: unknown, defaultOrigin: string): ClientConfig {
    if (value === undefined) throw new ConfigError("missing");
    return validateConfig(value, defaultOrigin);
}
