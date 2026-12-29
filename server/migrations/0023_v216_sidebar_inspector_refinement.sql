-- Fairy V2.16: Sidebar & Inspector Refinement, Timeline System Events,
-- Always-On Local Tools & Global Connectors, and Single-Bot Exclusive Streamable HTTP MCP.
-- Idempotent migration with schema-scoped constraint checks.

-- 1. messages: extend role CHECK to include 'system_event' + structured system_event JSONB payload.
ALTER TABLE messages
    ADD COLUMN IF NOT EXISTS system_event JSONB NULL;

DO $$
DECLARE
    c_name TEXT;
BEGIN
    FOR c_name IN
        SELECT conname
        FROM pg_constraint
        WHERE conrelid = format('%I.%I', current_schema(), 'messages')::regclass
          AND connamespace = current_schema()::regnamespace
          AND contype = 'c'
          AND pg_get_constraintdef(oid) LIKE '%role%'
    LOOP
        EXECUTE format('ALTER TABLE messages DROP CONSTRAINT %I', c_name);
    END LOOP;

    ALTER TABLE messages
        ADD CONSTRAINT messages_role_check
        CHECK (role IN ('user', 'assistant', 'system_event'));
END $$;

-- 2. mcp_servers: add bot_id FK + extend scope to ('global', 'user', 'bot') + composite constraint & index.
ALTER TABLE mcp_servers
    ADD COLUMN IF NOT EXISTS bot_id UUID NULL REFERENCES bots(id) ON DELETE CASCADE;

DO $$
DECLARE
    c_name TEXT;
BEGIN
    FOR c_name IN
        SELECT conname
        FROM pg_constraint
        WHERE conrelid = format('%I.%I', current_schema(), 'mcp_servers')::regclass
          AND connamespace = current_schema()::regnamespace
          AND contype = 'c'
          AND (
              conname IN ('mcp_servers_scope_check', 'chk_mcp_scope_owner')
              OR pg_get_constraintdef(oid) LIKE '%scope%'
          )
    LOOP
        EXECUTE format('ALTER TABLE mcp_servers DROP CONSTRAINT %I', c_name);
    END LOOP;

    ALTER TABLE mcp_servers
        ADD CONSTRAINT mcp_servers_scope_check
        CHECK (scope IN ('global', 'user', 'bot'));

    ALTER TABLE mcp_servers
        ADD CONSTRAINT chk_mcp_scope_owner
        CHECK (
            (scope = 'global' AND owner_user_id IS NULL AND bot_id IS NULL) OR
            (scope = 'user'   AND owner_user_id IS NOT NULL AND bot_id IS NULL AND force_read_only = false) OR
            (scope = 'bot'    AND owner_user_id IS NOT NULL AND bot_id IS NOT NULL AND force_read_only = false)
        );
END $$;

CREATE INDEX IF NOT EXISTS idx_mcp_servers_bot_scope
    ON mcp_servers (owner_user_id, bot_id, is_enabled)
    WHERE scope = 'bot';

-- 3. Always-on local tools for all existing bots (column default is already true).
UPDATE bots
SET allow_client_tools = true,
    updated_at = now()
WHERE allow_client_tools = false;

-- 4. Retire per-bot global connector filtering (keep table for zero-downtime rollback compatibility).
DELETE FROM bot_connector_overrides;
