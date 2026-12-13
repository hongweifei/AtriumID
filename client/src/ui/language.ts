import { SUPPORTED_LOCALES, type Locale, type Translator } from "../i18n";
import { h } from "./dom";

export function languageSelect(
    translator: Translator,
    className: string,
    onChange: (locale: Locale) => void,
): HTMLSelectElement {
    const select = h("select", {
        className,
        "aria-label": translator.t("language.label"),
    });
    for (const locale of SUPPORTED_LOCALES) {
        const option = h("option", { value: locale, text: translator.t(`language.${locale}`) });
        option.selected = translator.locale === locale;
        select.append(option);
    }
    select.addEventListener("change", () => {
        const value = select.value;
        if (value === "zh-CN" || value === "en-US") onChange(value);
    });
    return select;
}
