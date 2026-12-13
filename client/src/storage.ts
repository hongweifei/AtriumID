export interface KeyValueStore {
    get(key: string): string | null;
    set(key: string, value: string): void;
    remove(key: string): void;
}

export function browserStore(): KeyValueStore {
    return {
        get(key) {
            return window.localStorage.getItem(key);
        },
        set(key, value) {
            window.localStorage.setItem(key, value);
        },
        remove(key) {
            window.localStorage.removeItem(key);
        },
    };
}
