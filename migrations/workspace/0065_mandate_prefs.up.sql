-- Предпочтения при запросе полномочий (Unified Execution Environment §6.5):
-- mandate_pref хранит последние СОГЛАСОВАННЫЕ пользователем ограничения по
-- области (среда/тип операции/канал) для предварительного заполнения следующей
-- карточки запроса. Ключ (user_id, key) — у пользователя живёт одно последнее
-- решение по области (upsert перезаписывает предыдущее).
--
-- ВАЖНО (§6.5, §6.4): предпочтение — НЕ действующий Mandate и никогда не даёт
-- доступа: оно только предзаполняет карточку, решение принимает человек.
-- Idempotent on re-run (MigrateAll).

CREATE TABLE IF NOT EXISTS public.mandate_pref (
    user_id TEXT NOT NULL,
    -- Ключ области: "target:<id>" | "operation:<op>" | "channel:<id>".
    key TEXT NOT NULL,
    -- Одобренные ограничения: {operations, allowed_paths, denied_paths,
    -- network_access, network_policy: {allowed_hosts, allowed_ports,
    -- denied_hosts}, expires_in_seconds, workspace_id, saved_from_mandate,
    -- saved_by, saved_at}.
    value JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, key)
);

CREATE INDEX IF NOT EXISTS mandate_pref_user_idx ON public.mandate_pref (user_id);
