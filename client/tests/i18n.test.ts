import { describe, expect, it } from "vitest";
import { catalogs, enUS, zhCN } from "../src/i18n/catalog";
import { LOCALE_STORAGE_KEY, resolveLocale, Translator } from "../src/i18n";
import type { KeyValueStore } from "../src/storage";

class MemoryStore implements KeyValueStore {
    private readonly values = new Map<string, string>();

    public get(key: string): string | null {
        return this.values.get(key) ?? null;
    }

    public set(key: string, value: string): void {
        this.values.set(key, value);
    }

    public remove(key: string): void {
        this.values.delete(key);
    }
}

describe("i18n catalogs", () => {
    it("keep every catalog complete and translated", () => {
        const zhKeys = Object.keys(zhCN).sort();
        const enKeys = Object.keys(enUS).sort();
        expect(enKeys).toEqual(zhKeys);
        expect(Object.keys(catalogs)).toEqual(["zh-CN", "en-US"]);
        for (const catalog of [zhCN, enUS]) {
            for (const value of Object.values(catalog)) {
                expect(value.trim().length).toBeGreaterThan(0);
            }
        }
    });

    it("interpolates named placeholders and leaves missing ones untouched", () => {
        const translator = new Translator(new MemoryStore(), "zh-CN");
        expect(translator.t("rooms.unread", { count: 3 })).toBe("3 条未读");
        expect(translator.t("config.errors.uri", { field: "logoUri" })).toBe(
            "logoUri 必须是 https 地址或以 / 开头的站内路径。",
        );
    });

    it("uses the stored manual locale and persists a switch", () => {
        const store = new MemoryStore();
        const translator = new Translator(store, "zh-CN");
        expect(translator.locale).toBe("zh-CN");
        translator.setLocale("en-US");
        expect(store.get(LOCALE_STORAGE_KEY)).toBe("en-US");
        expect(new Translator(store, "zh-CN").locale).toBe("en-US");
    });

    it("detects the initial locale from the browser language", () => {
        expect(resolveLocale("zh-TW", null)).toBe("zh-CN");
        expect(resolveLocale("zh-Hans-CN", null)).toBe("zh-CN");
        expect(resolveLocale("en-GB", null)).toBe("en-US");
        expect(resolveLocale("fr-FR", "en-US")).toBe("en-US");
        expect(resolveLocale("fr-FR", "invalid")).toBe("en-US");
    });
});
