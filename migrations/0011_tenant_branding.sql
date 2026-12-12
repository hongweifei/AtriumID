ALTER TABLE app_tenant
    ADD COLUMN brand_name text NOT NULL DEFAULT '',
    ADD COLUMN brand_color text NOT NULL DEFAULT '',
    ADD COLUMN logo_data text NOT NULL DEFAULT '',
    ADD COLUMN support_email text NOT NULL DEFAULT '';
