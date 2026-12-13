# Vendored MAS templates and translations

Source: <https://github.com/element-hq/matrix-authentication-service>
Version: 1.31.0
Revision: `adb4d5ed6a7eb495874e3a25e16c5064ea84f6f5`
Image: `ghcr.io/element-hq/matrix-authentication-service@sha256:6010a05083a0a05458acbd534a55d040e73a3ea181a2c2f0b1c1abc7a2c37469`

The `templates/`, `translations/` and `LICENSE` files are copied from the pinned
image/source. Upstream licenses these files under
**AGPL-3.0-only OR LicenseRef-Element-Commercial** (not Apache-2.0); the full
AGPL text is in `LICENSE`; the commercial notice is in `LICENSE-COMMERCIAL`. Atrium modifications are limited to the templates
listed below and brand-neutral values in the translation files.

Atrium-modified templates:

- `templates/base.html` — branded shell, header, content card, theme link.
- `templates/app.html` — branded account React shell and the single controlled
  DOM brand script.
- `templates/pages/login.html` — branded login intro; form fields and routes
  unchanged.
- `templates/components/footer.html` — branded footer; policy/TOS/imprint
  contract unchanged.

Translation keys normalized across all locales because upstream embedded
protocol terms in otherwise visible strings:

- `common.mxid`
- `mas.registration_token.description`
- `mas.scope.mas_admin`
- `mas.scope.synapse_admin`
- `mas.upstream_oauth2.link_mismatch.heading`
- `mas.consent.this_will_setup`
- `mas.device_consent.description`
- `mas.legacy_consent.this_will_setup`
- `mas.upstream_oauth2.register.import_data.description`
- `mas.emails.recovery.headline`

English and Simplified Chinese additionally use organization-account wording
for `common.username`, `mas.login.username_or_email`, `mas.login.description`,
`action.create_account` and `mas.login.call_to_register`.

`UPSTREAM-MANIFEST` lists every upstream template/translation file that must be
present. `mas-cli templates check` must pass after any MAS upgrade.

Re-sync procedure for a new MAS version:

1. Read the pinned image digest from `deploy/matrix/compose.yaml`.
2. Create a disposable container and copy
   `/usr/local/share/mas-cli/templates` and
   `/usr/local/share/mas-cli/translations` into this directory, replacing the
   old trees.
3. Copy upstream `LICENSE` and `LICENSE-COMMERCIAL` from the matching source revision.
4. Re-apply the Atrium template changes above, then regenerate
   `UPSTREAM-MANIFEST` with:
   `find templates translations -type f | sort > UPSTREAM-MANIFEST`.
5. Run `mas-cli templates check` with the deployment config and
   `go test ./deploy/matrix/mas-theme`.
