import type { KeyValueStore } from "../storage";
import { catalogs, type MessageKey } from "./catalog";

export type Locale = keyof typeof catalogs;
export type TranslationParams = Record<string, string | number>;

export const LOCALE_STORAGE_KEY = "atrium.client.locale.v1";
export const SUPPORTED_LOCALES: readonly Locale[] = ["zh-CN", "en-US"];

function isLocale(value: string | null): value is Locale {
    return value !== null && (SUPPORTED_LOCALES as readonly string[]).includes(value);
}

export function resolveLocale(navigatorLanguage: string, stored: string | null): Locale {
    if (isLocale(stored)) return stored;
    return navigatorLanguage.toLowerCase().startsWith("zh") ? "zh-CN" : "en-US";
}

function interpolate(template: string, params?: TranslationParams): string {
    if (!params) return template;
    return template.replace(/\{([a-zA-Z0-9_]+)\}/g, (match, name: string) => {
        const value = params[name];
        return value === undefined ? match : String(value);
    });
}

export class Translator {
    private current: Locale;

    public constructor(
        private readonly store: KeyValueStore,
        navigatorLanguage: string,
    ) {
        this.current = resolveLocale(navigatorLanguage, store.get(LOCALE_STORAGE_KEY));
    }

    public get locale(): Locale {
        return this.current;
    }

    public setLocale(locale: Locale): void {
        this.current = locale;
        this.store.set(LOCALE_STORAGE_KEY, locale);
    }

    public t(key: MessageKey, params?: TranslationParams): string {
        return interpolate(catalogs[this.current][key], params);
    }
}
