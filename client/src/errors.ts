import { MatrixError } from "matrix-js-sdk";
import type { MessageKey } from "./i18n/catalog";

export function errorMessageKey(error: unknown): MessageKey {
    if (error instanceof MatrixError) {
        switch (error.errcode) {
            case "M_UNKNOWN_TOKEN":
            case "M_MISSING_TOKEN":
                return "error.session";
            case "M_FORBIDDEN":
                return "error.forbidden";
            case "M_LIMIT_EXCEEDED":
                return "error.rateLimited";
            case "M_NOT_FOUND":
                return "error.notFound";
        }
    }
    if (error instanceof TypeError) return "error.network";
    return "error.generic";
}

export class AuthFlowError extends Error {
    public constructor(public readonly messageKey: MessageKey) {
        super(messageKey);
        this.name = "AuthFlowError";
    }
}
