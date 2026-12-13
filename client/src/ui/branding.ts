import type { ClientConfig } from "../config";
import { readableTextOn } from "../presentation";
import { h } from "./dom";

export function applyBranding(config: ClientConfig): void {
    const root = document.documentElement;
    root.style.setProperty("--primary", config.primaryColor);
    root.style.setProperty("--on-primary", readableTextOn(config.primaryColor));
    document.title = config.brandName;
}

export function initialMark(value: string): string {
    const trimmed = value.trim();
    return trimmed.length === 0 ? "A" : Array.from(trimmed)[0] ?? "A";
}

export function brandMark(config: ClientConfig, className = "brand-mark"): HTMLElement {
    const container = h("div", { className, "aria-hidden": "true" }, [
        h("span", { className: "brand-initial", text: initialMark(config.brandName) }),
    ]);
    if (config.logoUri !== undefined) {
        const image = h("img", { src: config.logoUri, alt: "", decoding: "async", loading: "eager" });
        container.append(image);
    }
    return container;
}
