import { EventType, Preset, Visibility, type MatrixClient } from "matrix-js-sdk";
import type { Translator } from "../i18n";
import { validateCreateRoom } from "../security";
import { clear, h } from "./dom";

export class RoomCreator {
    private overlay: HTMLElement | null = null;
    private busy = false;
    private error: string | null = null;

    public constructor(
        private readonly client: MatrixClient,
        private readonly t: Translator,
        private readonly onCreated: (roomId: string | null) => void,
    ) {}

    public open(): void {
        if (this.overlay !== null) return;
        this.render();
    }

    private close(): void {
        this.overlay?.remove();
        this.overlay = null;
        this.onCreated(null);
    }

    private render(): void {
        if (this.overlay === null) {
            this.overlay = h("div", { className: "modal-backdrop" });
            this.overlay.addEventListener("click", (event) => {
                if (event.target === this.overlay) this.close();
            });
            document.body.append(this.overlay);
        }
        clear(this.overlay);

        const name = h("input", {
            type: "text",
            className: "security-input",
            "aria-label": this.t.t("rooms.createName"),
            placeholder: this.t.t("rooms.createNamePlaceholder"),
            autocomplete: "off",
            maxlength: 64,
            disabled: this.busy,
        }) as HTMLInputElement;
        const invites = h("textarea", {
            className: "security-input create-invites",
            "aria-label": this.t.t("rooms.createInvites"),
            placeholder: this.t.t("rooms.createInvitesPlaceholder"),
            rows: 3,
            spellcheck: "false",
            disabled: this.busy,
        }) as HTMLTextAreaElement;
        const isPrivate = h("input", {
            type: "checkbox",
            id: "create-private",
            checked: true,
            disabled: true,
        }) as HTMLInputElement;

        const nameError = h("p", { className: "field-error", role: "alert", hidden: true });
        const inviteError = h("p", { className: "field-error", role: "alert", hidden: true });
        const formError = h("p", { className: "security-error", role: "alert", text: this.error ?? "" });
        formError.hidden = this.error === null;

        const submit = h("button", {
            type: "submit",
            className: "primary-button",
            disabled: this.busy,
            text: this.busy ? this.t.t("rooms.creating") : this.t.t("rooms.createSubmit"),
        });

        const form = h("form", { className: "create-room-form" }, [
            h("label", { className: "security-field" }, [
                h("span", { className: "security-label", text: this.t.t("rooms.createName") }),
                name,
                nameError,
            ]),
            h("label", { className: "security-field" }, [
                h("span", { className: "security-label", text: this.t.t("rooms.createInvites") }),
                invites,
                h("span", { className: "field-hint", text: this.t.t("rooms.createInvitesHint") }),
                inviteError,
            ]),
            h("label", { className: "checkbox-field" }, [
                isPrivate,
                h("span", {}, [
                    h("strong", { text: this.t.t("rooms.createPrivate") }),
                    h("span", { className: "field-hint", text: this.t.t("rooms.createPrivateHint") }),
                ]),
            ]),
            formError,
            submit,
        ]);

        form.addEventListener("submit", (event) => {
            event.preventDefault();
            const validation = validateCreateRoom({ name: name.value, invitesText: invites.value, isPrivate: true });
            nameError.hidden = validation.errors.name === undefined;
            nameError.textContent = validation.errors.name === undefined ? "" : this.t.t(validation.errors.name);
            inviteError.hidden = validation.errors.invites === undefined;
            inviteError.textContent = validation.errors.invites === undefined ? "" : this.t.t(validation.errors.invites);
            if (!validation.ok) {
                (validation.errors.name === undefined ? invites : name).focus();
                return;
            }
            void this.submit(validation.name, validation.invites, submit);
        });

        const close = h("button", {
            type: "button",
            className: "icon-button modal-close",
            "aria-label": this.t.t("security.close"),
            title: this.t.t("security.close"),
        }, [h("span", { "aria-hidden": "true", text: "×" })]);
        close.addEventListener("click", () => this.close());

        this.overlay.append(
            h("section", { className: "modal-card", role: "dialog", "aria-modal": "true", "aria-labelledby": "create-room-title" }, [
                h("header", { className: "modal-head" }, [
                    h("h2", { id: "create-room-title", className: "modal-title", text: this.t.t("rooms.createTitle") }),
                    close,
                ]),
                form,
            ]),
        );
        name.focus();
    }

    private async submit(name: string, invites: string[], button: HTMLButtonElement): Promise<void> {
        this.busy = true;
        this.error = null;
        button.disabled = true;
        button.textContent = this.t.t("rooms.creating");
        try {
            const response = await this.client.createRoom({
                name,
                visibility: Visibility.Private,
                preset: Preset.PrivateChat,
                invite: invites,
                is_direct: false,
                initial_state: [
                    {
                        type: EventType.RoomEncryption,
                        state_key: "",
                        content: { algorithm: "m.megolm.v1.aes-sha2" },
                    },
                ],
            });
            this.overlay?.remove();
            this.overlay = null;
            this.onCreated(response.room_id);
        } catch {
            this.busy = false;
            this.error = this.t.t("rooms.createFailed");
            this.render();
        }
    }
}
