-- Alert и Watch (docs/execution-control-plane.md §3.10, §3.9, §12, §13):
-- workspace_alert — алерты Alert Engine с дедупликацией по dedup_key
-- (повтор события обновляет активный алерт, второго не создаёт) и полной
-- достоверностью §12.4; workspace_watch — подписки пользователей на события
-- (Watch Service §15.1), строго self-scope. Idempotent on re-run (MigrateAll).

CREATE TABLE IF NOT EXISTS public.workspace_alert (
    id TEXT PRIMARY KEY,
    -- Детерминированное правило, породившее алерт (§12.3).
    rule_id TEXT NOT NULL,
    source TEXT NOT NULL CHECK (source IN ('rule', 'policy', 'analyzer', 'supervisor', 'adapter')),
    severity TEXT NOT NULL CHECK (severity IN ('critical', 'attention', 'informational')),
    title TEXT NOT NULL,
    detail TEXT NOT NULL DEFAULT '',
    -- Корреляция (§12.5): заполняются все применимые идентификаторы.
    run_id TEXT NOT NULL DEFAULT '',
    target_id TEXT NOT NULL DEFAULT '',
    workspace_id TEXT NOT NULL DEFAULT '',
    mandate_id TEXT NOT NULL DEFAULT '',
    operation_id TEXT NOT NULL DEFAULT '',
    session_id TEXT NOT NULL DEFAULT '',
    -- Подтверждающие события (§12.4): event_id журнала наблюдений.
    evidence_refs JSONB NOT NULL DEFAULT '[]',
    basis TEXT NOT NULL CHECK (basis IN ('confirmed', 'policy_violation', 'analyzer_finding', 'model_assessment', 'unknown')),
    confidence DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (confidence >= 0 AND confidence <= 1),
    assessment TEXT NOT NULL DEFAULT '',
    impact TEXT NOT NULL DEFAULT '',
    recommended_action TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'acknowledged', 'resolved', 'expired')),
    dedup_key TEXT NOT NULL,
    occurrences INTEGER NOT NULL DEFAULT 1 CHECK (occurrences >= 1),
    first_seen_at TIMESTAMPTZ NOT NULL,
    last_seen_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at TIMESTAMPTZ
);

-- Дедупликация активных алертов: один открытый алерт на ключ (§12.1);
-- закрытые (resolved/expired) освобождают ключ для следующего события.
CREATE UNIQUE INDEX IF NOT EXISTS workspace_alert_active_dedup_idx
    ON public.workspace_alert (dedup_key) WHERE status IN ('open', 'acknowledged');
CREATE INDEX IF NOT EXISTS workspace_alert_status_severity_idx
    ON public.workspace_alert (status, severity);
CREATE INDEX IF NOT EXISTS workspace_alert_run_idx
    ON public.workspace_alert (run_id, last_seen_at DESC);
CREATE INDEX IF NOT EXISTS workspace_alert_target_idx
    ON public.workspace_alert (target_id, last_seen_at DESC);
CREATE INDEX IF NOT EXISTS workspace_alert_dedup_idx ON public.workspace_alert (dedup_key);

CREATE TABLE IF NOT EXISTS public.workspace_watch (
    id TEXT PRIMARY KEY,
    -- Владелец подписки (self-scope, §16.2).
    owner_id TEXT NOT NULL,
    name TEXT NOT NULL,
    scope_type TEXT NOT NULL CHECK (scope_type IN ('run', 'target', 'workspace', 'mandate', 'event_type', 'risk')),
    -- Идентификатор объекта или паттерн (суффиксный '*').
    scope_ref TEXT NOT NULL DEFAULT '',
    event_types JSONB NOT NULL DEFAULT '[]',
    min_severity TEXT NOT NULL DEFAULT 'informational',
    channels JSONB NOT NULL DEFAULT '["in_app"]',
    expires_at TIMESTAMPTZ,
    aggregation TEXT NOT NULL DEFAULT 'immediate' CHECK (aggregation IN ('immediate', 'digest')),
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS workspace_watch_owner_idx ON public.workspace_watch (owner_id);
