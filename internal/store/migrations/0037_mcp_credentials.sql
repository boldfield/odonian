-- Credentials for the MCP endpoint's OAuth authorization server
-- (docs/features/mcp-server.md, "Stored credentials"). Codes and tokens are
-- stored only as SHA-256 hashes (hex), which are the primary keys.

CREATE TABLE mcp_grant (
    id             TEXT PRIMARY KEY,
    github_user_id INTEGER NOT NULL,
    github_login   TEXT NOT NULL,
    client_id      TEXT NOT NULL,
    resource       TEXT NOT NULL,
    created_at     TEXT NOT NULL,
    expires_at     TEXT NOT NULL,
    revoked_at     TEXT,
    revoked_reason TEXT
);
CREATE INDEX idx_mcp_grant_github_user ON mcp_grant(github_user_id);
CREATE INDEX idx_mcp_grant_client ON mcp_grant(client_id);

CREATE TABLE mcp_auth_code (
    code_hash      TEXT PRIMARY KEY,
    client_id      TEXT NOT NULL,
    redirect_uri   TEXT NOT NULL,
    code_challenge TEXT NOT NULL,
    resource       TEXT NOT NULL,
    github_user_id INTEGER NOT NULL,
    github_login   TEXT NOT NULL,
    expires_at     TEXT NOT NULL,
    used_at        TEXT,
    grant_id       TEXT REFERENCES mcp_grant(id)
);
CREATE INDEX idx_mcp_auth_code_grant ON mcp_auth_code(grant_id);

CREATE TABLE mcp_access_token (
    token_hash TEXT PRIMARY KEY,
    grant_id   TEXT NOT NULL REFERENCES mcp_grant(id),
    expires_at TEXT NOT NULL
);
CREATE INDEX idx_mcp_access_token_grant ON mcp_access_token(grant_id);

CREATE TABLE mcp_refresh_token (
    token_hash TEXT PRIMARY KEY,
    grant_id   TEXT NOT NULL REFERENCES mcp_grant(id),
    created_at TEXT NOT NULL,
    used_at    TEXT
);
CREATE INDEX idx_mcp_refresh_token_grant ON mcp_refresh_token(grant_id);
