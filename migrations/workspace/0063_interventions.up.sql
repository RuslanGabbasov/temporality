-- Intervention (docs/execution-control-plane.md §3.8, §6): адресное
-- вмешательство пользователя в ход исполнения — самостоятельная сущность
-- Control Plane, а не сообщение Conversation. Жизненный цикл §6.5
-- (created → validating → accepted → executing → delivered → acknowledged →
-- applied | failed | expired | cancelled), повтор команды по client_request_id
-- не выполняет второе применение (§15.5). Idempotent on re-run (MigrateAll).

CREATE TABLE IF NOT EXISTS public.intervention (
    id TEXT PRIMARY KEY,
    -- Тип (§6.3): инструктивные и управляющие команды.
    type TEXT NOT NULL CHECK (type IN (
        'instruction', 'clarification', 'replan', 'request_explanation',
        'pause_run', 'resume_run', 'stop_operation', 'stop_run', 'close_session',
        'suspend_mandate', 'resume_mandate', 'restrict_mandate', 'revoke_mandate',
        'emergency_stop_target')),
    -- Уровень адресации (§6.2): явный scope каждого вмешательства.
    scope_type TEXT NOT NULL CHECK (scope_type IN ('run', 'operation', 'session', 'mandate', 'target')),
    run_id TEXT NOT NULL DEFAULT '',
    target_id TEXT NOT NULL DEFAULT '',
    operation_id TEXT NOT NULL DEFAULT '',
    session_id TEXT NOT NULL DEFAULT '',
    mandate_id TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    -- Текст инструкции агенту (инструктивные типы).
    content TEXT NOT NULL DEFAULT '',
    -- Немедленные ограничения (§6.8): технические ограничения, применяемые
    -- не дожидаясь интерпретации агентом.
    constraints JSONB NOT NULL DEFAULT '{}',
    -- Фактический результат применения: статус каждого под-действия (§7.9).
    result JSONB NOT NULL DEFAULT '{}',
    -- Ключ идемпотентности запроса (§15.5).
    client_request_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'created' CHECK (status IN (
        'created', 'validating', 'accepted', 'executing', 'delivered',
        'acknowledged', 'applied', 'failed', 'expired', 'cancelled')),
    failed_reason TEXT NOT NULL DEFAULT '',
    -- Подтверждение агента (§6.7): как понял требование и что меняет в плане.
    understanding TEXT NOT NULL DEFAULT '',
    plan_changes TEXT NOT NULL DEFAULT '',
    -- Основание применения (§2.5): confirmed | inferred.
    applied_evidence TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    delivered_at TIMESTAMPTZ,
    acknowledged_at TIMESTAMPTZ,
    applied_at TIMESTAMPTZ,
    expires_at TIMESTAMPTZ
);

-- Повтор запроса с тем же ключом не создаёт второго вмешательства (§15.5).
CREATE UNIQUE INDEX IF NOT EXISTS intervention_client_request_idx
    ON public.intervention (created_by, client_request_id) WHERE client_request_id <> '';
CREATE INDEX IF NOT EXISTS intervention_run_idx ON public.intervention (run_id, created_at DESC);
CREATE INDEX IF NOT EXISTS intervention_target_idx ON public.intervention (target_id, created_at DESC);
CREATE INDEX IF NOT EXISTS intervention_operation_idx ON public.intervention (operation_id);
CREATE INDEX IF NOT EXISTS intervention_mandate_idx ON public.intervention (mandate_id);
CREATE INDEX IF NOT EXISTS intervention_status_idx ON public.intervention (status);
CREATE INDEX IF NOT EXISTS intervention_created_by_idx ON public.intervention (created_by, created_at DESC);
