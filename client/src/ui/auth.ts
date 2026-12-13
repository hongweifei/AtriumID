import type { ClientConfig, ConfigError } from "../config";
import type { Locale, Translator } from "../i18n";
import { brandMark } from "./branding";
import { h } from "./dom";
import { languageSelect } from "./language";

export interface AuthScreenState {
    busy: boolean;
    error: string | null;
    status: string | null;
    busyLabel: string;
}

export interface AuthScreenHandlers {
    onSignIn: () => void;
    onLocaleChange: (locale: Locale) => void;
}

export function renderAuthScreen(
    root: HTMLElement,
    config: ClientConfig,
    t: Translator,
    state: AuthScreenState,
    handlers: AuthScreenHandlers,
): void {
    const signInButton = h(
        "button",
        {
            type: "button",
            className: "primary-button",
            disabled: state.busy,
            "aria-busy": state.busy ? "true" : undefined,
        },
        [state.busy ? state.busyLabel : t.t("auth.signIn")],
    );
    signInButton.addEventListener("click", handlers.onSignIn);

    const feedback =
        state.error !== null
            ? h("div", { className: "auth-alert", role: "alert" }, [
                  h("h2", { className: "auth-alert-title", text: t.t("auth.errorTitle") }),
                  h("p", { text: state.error }),
              ])
            : state.status !== null
              ? h("p", { className: "auth-status", role: "status", text: state.status })
              : null;

    const footerLinks: HTMLElement[] = [];
    if (config.privacyUri !== undefined) {
        footerLinks.push(
            h("a", { href: config.privacyUri, rel: "noopener noreferrer", target: "_blank" }, [
                t.t("auth.privacy"),
            ]),
        );
    }
    if (config.termsUri !== undefined) {
        footerLinks.push(
            h("a", { href: config.termsUri, rel: "noopener noreferrer", target: "_blank" }, [
                t.t("auth.terms"),
            ]),
        );
    }

    const card = h("main", { className: "auth-card" }, [
        brandMark(config, "brand-mark brand-mark-large"),
        h("h1", { className: "auth-title", text: config.brandName }),
        h("p", { className: "auth-tagline", text: t.t("auth.tagline") }),
        ...(feedback === null ? [] : [feedback]),
        signInButton,
    ]);
    if (footerLinks.length > 0) {
        card.append(h("footer", { className: "auth-footer" }, footerLinks));
    }

    root.replaceChildren(
        h("div", { className: "auth-screen" }, [
            h("header", { className: "auth-topbar" }, [
                h("span", { className: "auth-brand-name", text: config.brandName }),
                languageSelect(t, "language-select", handlers.onLocaleChange),
            ]),
            card,
        ]),
    );
}

export function renderSplash(root: HTMLElement, message: string, brandName: string): void {
    root.replaceChildren(
        h("div", { className: "splash-screen", role: "status", "aria-live": "polite" }, [
            h("div", { className: "splash-mark", "aria-hidden": "true", text: brandName.trim().slice(0, 1) }),
            h("p", { className: "splash-text", text: message }),
        ]),
    );
}

export function renderConfigError(
    root: HTMLElement,
    t: Translator,
    error: ConfigError,
    onLocaleChange: (locale: Locale) => void,
): void {
    const message = t.t(error.messageKey, error.field === undefined ? undefined : { field: error.field });
    const reload = h("button", { type: "button", className: "primary-button", text: t.t("common.reload") });
    reload.addEventListener("click", () => window.location.reload());
    root.replaceChildren(
        h("div", { className: "error-screen" }, [
            h("header", { className: "auth-topbar" }, [
                h("span", { className: "auth-brand-name", text: "Atrium" }),
                languageSelect(t, "language-select", onLocaleChange),
            ]),
            h("main", { className: "error-card", role: "alert" }, [
                h("h1", { className: "error-title", text: t.t("config.title") }),
                h("p", { className: "error-message", text: message }),
                h("p", { className: "error-hint", text: t.t("config.hint") }),
                reload,
            ]),
        ]),
    );
}

export function renderFatalScreen(root: HTMLElement, title: string, message: string): void {
    root.replaceChildren(
        h("div", { className: "error-screen" }, [
            h("main", { className: "error-card", role: "alert" }, [
                h("h1", { className: "error-title", text: title }),
                h("p", { className: "error-message", text: message }),
            ]),
        ]),
    );
}
