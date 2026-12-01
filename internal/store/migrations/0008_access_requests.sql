-- +goose Up
-- Access requests from the public landing page (POST /api/v1/access-requests).
-- No raw IP is stored: ip_hash is sha256(server-side salt + IP). status is
-- the owner's decision; approving only records it (onboarding is manual).
CREATE TABLE access_requests (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    created_at  TEXT    NOT NULL,
    name        TEXT    NOT NULL,
    email       TEXT    NOT NULL,
    company     TEXT,
    role        TEXT,
    message     TEXT,
    ip_hash     TEXT    NOT NULL,
    user_agent  TEXT,
    status      TEXT    NOT NULL DEFAULT 'new' CHECK (status IN ('new', 'approved', 'declined')),
    handled_at  TEXT
);
CREATE INDEX idx_access_requests_created_at ON access_requests (created_at DESC);
CREATE INDEX idx_access_requests_email ON access_requests (email, created_at);

-- +goose Down
DROP INDEX idx_access_requests_email;
DROP INDEX idx_access_requests_created_at;
DROP TABLE access_requests;
