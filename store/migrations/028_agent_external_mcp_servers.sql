-- 028_agent_external_mcp_servers.sql: Managed External MCP Server Registry

CREATE TABLE IF NOT EXISTS agent_external_mcp_servers (
    id                           VARCHAR(64) PRIMARY KEY,
    name                         VARCHAR(128) NOT NULL UNIQUE,
    namespace                    VARCHAR(64) NOT NULL DEFAULT '',
    transport                    VARCHAR(32) NOT NULL,
    endpoint_url                 TEXT NOT NULL DEFAULT '',
    command_template_id          VARCHAR(64) NOT NULL DEFAULT '',
    auth_secret_enc              TEXT NOT NULL DEFAULT '',
    auth_header_name             VARCHAR(64) NOT NULL DEFAULT 'Authorization',
    visible_users_json           JSONB NOT NULL DEFAULT '[]'::jsonb,
    visible_clusters_json        JSONB NOT NULL DEFAULT '[]'::jsonb,
    direct_tools_mode            VARCHAR(32) NOT NULL DEFAULT 'search',
    direct_tools_json            JSONB NOT NULL DEFAULT '[]'::jsonb,
    approved_readonly_tools_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    catalog_schema_sha256        CHAR(64) NOT NULL DEFAULT '',
    idle_timeout_sec             INT NOT NULL DEFAULT 600,
    enabled                      BOOLEAN NOT NULL DEFAULT FALSE,
    health_status                VARCHAR(32) NOT NULL DEFAULT 'unknown',
    health_error                 TEXT NOT NULL DEFAULT '',
    revision                     BIGINT NOT NULL DEFAULT 1,
    updated_by                   VARCHAR(128) NOT NULL DEFAULT '',
    created_at                   TIMESTAMPTZ(3) NOT NULL DEFAULT NOW(),
    updated_at                   TIMESTAMPTZ(3) NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_agent_external_mcp_servers_enabled
    ON agent_external_mcp_servers (enabled);

CREATE INDEX IF NOT EXISTS idx_agent_external_mcp_servers_namespace
    ON agent_external_mcp_servers (namespace);
