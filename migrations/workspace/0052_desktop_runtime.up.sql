-- Local Runtime of the desktop protocol (temporality.desktop/1, §10.2,
-- §10.5–§10.7): the execution-node registry and the tool request queue live in
-- the database so the execution state survives a kernel restart. Execution
-- sessions are the same tool_request rows (session_id + authorized/started/
-- finished marks).
CREATE TABLE IF NOT EXISTS public.desktop_execution_node (
    id TEXT PRIMARY KEY,
    owner_id TEXT NOT NULL,
    os TEXT NOT NULL DEFAULT 'unknown',
    client_version TEXT NOT NULL DEFAULT '',
    available_tools JSONB NOT NULL DEFAULT '[]'::jsonb,
    security_status TEXT NOT NULL DEFAULT 'ok',
    registered_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS desktop_execution_node_owner_idx
    ON public.desktop_execution_node(owner_id);

CREATE TABLE IF NOT EXISTS public.desktop_tool_request (
    request_id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    node_id TEXT NOT NULL,
    task_id TEXT NOT NULL DEFAULT '',
    saga_id TEXT NOT NULL DEFAULT '',
    agent_id TEXT NOT NULL DEFAULT '',
    supervisor_context_id TEXT NOT NULL DEFAULT '',
    tool_id TEXT NOT NULL,
    tool_version TEXT NOT NULL,
    arguments JSONB NOT NULL DEFAULT '{}'::jsonb,
    working_directory TEXT NOT NULL DEFAULT '',
    requested_resources JSONB NOT NULL DEFAULT '[]'::jsonb,
    expected_effects JSONB NOT NULL DEFAULT '[]'::jsonb,
    expected_result_schema JSONB,
    risk_context JSONB,
    requested_capabilities JSONB,
    project TEXT NOT NULL DEFAULT '',
    operation_id TEXT NOT NULL DEFAULT '',
    payload_hash TEXT NOT NULL,
    timeout_seconds BIGINT,
    expires_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    authorized_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at TIMESTAMPTZ,
    finished_at TIMESTAMPTZ,
    session_id TEXT NOT NULL,
    status TEXT NOT NULL
        CHECK (status IN ('authorized','awaiting_human','running','completed','failed','denied','cancelled')),
    result_status TEXT,
    exit_code INTEGER,
    output TEXT NOT NULL DEFAULT '',
    output_truncated BOOLEAN NOT NULL DEFAULT false,
    result_data JSONB,
    redactions JSONB,
    provenance JSONB
);

CREATE INDEX IF NOT EXISTS desktop_tool_request_user_idx
    ON public.desktop_tool_request(user_id);
CREATE INDEX IF NOT EXISTS desktop_tool_request_node_idx
    ON public.desktop_tool_request(node_id);
CREATE INDEX IF NOT EXISTS desktop_tool_request_status_idx
    ON public.desktop_tool_request(status);
CREATE INDEX IF NOT EXISTS desktop_tool_request_created_idx
    ON public.desktop_tool_request(created_at);
