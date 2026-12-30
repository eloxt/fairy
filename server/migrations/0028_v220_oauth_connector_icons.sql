-- Fairy V2.20: OAuth connector app custom uploaded icons (raster PNG/JPEG/WebP <= 2 MiB)

ALTER TABLE oauth_connector_apps
    ADD COLUMN IF NOT EXISTS icon_updated_at TIMESTAMPTZ NULL;

CREATE TABLE IF NOT EXISTS oauth_connector_app_icons (
    app_id       UUID PRIMARY KEY REFERENCES oauth_connector_apps(id) ON DELETE CASCADE,
    content_type TEXT NOT NULL CHECK (content_type IN ('image/png', 'image/jpeg', 'image/webp')),
    data         BYTEA NOT NULL CHECK (octet_length(data) > 0 AND octet_length(data) <= 2097152),
    etag         TEXT NOT NULL,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
