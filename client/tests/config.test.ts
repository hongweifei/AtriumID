import { describe, expect, it } from "vitest";
import { ConfigError, readWindowConfig, validateConfig } from "../src/config";

const ORIGIN = "https://matrix.example.com";

describe("validateConfig", () => {
    it("defaults the homeserver to the page origin and the primary color", () => {
        const config = validateConfig({ brandName: "示例组织" }, ORIGIN);
        expect(config.homeserverUrl).toBe(ORIGIN);
        expect(config.brandName).toBe("示例组织");
        expect(config.primaryColor).toBe("#2563EB");
        expect(config.logoUri).toBeUndefined();
    });

    it("normalizes an explicit homeserver URL and accepts branding links", () => {
        const config = validateConfig(
            {
                brandName: "Example",
                homeserverUrl: "https://chat.example.com/base/",
                primaryColor: "#1a2b3c",
                logoUri: "/brand/logo.svg",
                privacyUri: "https://example.com/privacy",
                termsUri: "/terms",
            },
            ORIGIN,
        );
        expect(config.homeserverUrl).toBe("https://chat.example.com/base");
        expect(config.primaryColor).toBe("#1A2B3C");
        expect(config.logoUri).toBe("/brand/logo.svg");
        expect(config.privacyUri).toBe("https://example.com/privacy");
        expect(config.termsUri).toBe("/terms");
    });

    it.each([
        "",
        "ftp://example.com",
        "https://user:pass@example.com",
        "https://example.com/?a=1",
        "https://example.com/#fragment",
        "relative/path",
    ])("rejects an unsafe homeserver URL: %s", (homeserverUrl) => {
        expect(() => validateConfig({ brandName: "Example", homeserverUrl }, ORIGIN)).toThrow(ConfigError);
    });

    it("rejects invalid colors and URIs", () => {
        expect(() => validateConfig({ brandName: "Example", primaryColor: "blue" }, ORIGIN)).toThrow(ConfigError);
        expect(() => validateConfig({ brandName: "Example", logoUri: "javascript:alert(1)" }, ORIGIN)).toThrow(
            ConfigError,
        );
        expect(() => validateConfig({ brandName: "Example", privacyUri: "//example.com" }, ORIGIN)).toThrow(
            ConfigError,
        );
    });

    it("requires a service name and an object document", () => {
        expect(() => validateConfig({}, ORIGIN)).toThrow(ConfigError);
        expect(() => validateConfig({ brandName: "   " }, ORIGIN)).toThrow(ConfigError);
        expect(() => validateConfig(null, ORIGIN)).toThrow(ConfigError);
        expect(() => validateConfig([], ORIGIN)).toThrow(ConfigError);
    });

    it("reports the field and message key of invalid branding", () => {
        try {
            validateConfig({ brandName: "Example", primaryColor: "#12345" }, ORIGIN);
            expect.unreachable();
        } catch (error) {
            expect(error).toBeInstanceOf(ConfigError);
            const configError = error as ConfigError;
            expect(configError.code).toBe("primaryColor");
            expect(configError.messageKey).toBe("config.errors.primaryColor");
        }
    });
});

describe("readWindowConfig", () => {
    it("distinguishes a missing config script from an invalid document", () => {
        expect(() => readWindowConfig(undefined, ORIGIN)).toThrow(ConfigError);
        try {
            readWindowConfig(undefined, ORIGIN);
        } catch (error) {
            expect((error as ConfigError).messageKey).toBe("config.errors.missing");
        }
        expect(() => readWindowConfig("not an object", ORIGIN)).toThrow(ConfigError);
    });

    it("re-reads a replaced runtime config on reload instead of caching it", () => {
        const first = readWindowConfig({ brandName: "First", primaryColor: "#111111" }, ORIGIN);
        expect(first.brandName).toBe("First");

        const second = readWindowConfig(
            { brandName: "Second", primaryColor: "#222222", homeserverUrl: "https://chat.example.com" },
            ORIGIN,
        );
        expect(second).toEqual({
            brandName: "Second",
            primaryColor: "#222222",
            homeserverUrl: "https://chat.example.com",
        });
        expect(first.brandName).toBe("First");

        expect(() => readWindowConfig({ brandName: "Second", primaryColor: "#22222" }, ORIGIN)).toThrow(ConfigError);
    });
});
