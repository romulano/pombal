CREATE TABLE IF NOT EXISTS inboxes (
    id           TEXT PRIMARY KEY,
    provider     TEXT        NOT NULL,
    address      TEXT        NOT NULL,
    public_inbox BOOLEAN     NOT NULL DEFAULT FALSE,
    credentials  JSONB       NOT NULL DEFAULT '{}'::jsonb,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at   TIMESTAMPTZ,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS inboxes_provider_idx ON inboxes (provider);
CREATE INDEX IF NOT EXISTS inboxes_expires_at_idx ON inboxes (expires_at);

CREATE TABLE IF NOT EXISTS settings (
    key        TEXT PRIMARY KEY,
    value      TEXT        NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
