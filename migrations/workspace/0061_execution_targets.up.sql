-- Unified Execution Environment (docs/unified-execution-enviroment.md §2, §6):
-- единая модель сред исполнения — Execution Target (среда) и Execution
-- Workspace (рабочая область внутри среды) поверх существующих узлов
-- (desktop_execution_node) и мандатов (desktop_mandate). Регистрация машины
-- не означает предоставление доступа: доступ выдаёт только Mandate, который
-- здесь получает привязку к Run/Target/Workspace и статус жизненного цикла
-- (§6.3). Idempotent on re-run (MigrateAll).

CREATE TABLE IF NOT EXISTS public.execution_target (
    id TEXT PRIMARY KEY,
    owner_id TEXT NOT NULL,
    name TEXT NOT NULL,
    type TEXT NOT NULL CHECK (type IN ('native', 'workstation', 'server', 'vm', 'container')),
    adapter TEXT NOT NULL DEFAULT 'native',
    trust_level TEXT NOT NULL DEFAULT 'standard' CHECK (trust_level IN ('trusted', 'standard', 'untrusted')),
    org_unit_id TEXT NOT NULL DEFAULT '',
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    capabilities JSONB NOT NULL DEFAULT '[]',
    -- Привязка к desktop-узлу (Workstation: машине пользователя); для Native пусто.
    node_id TEXT NOT NULL DEFAULT '',
    registered_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS public.execution_workspace (
    id TEXT PRIMARY KEY,
    target_id TEXT NOT NULL REFERENCES public.execution_target(id) ON DELETE CASCADE,
    owner_id TEXT NOT NULL,
    name TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('repository', 'directory', 'project', 'native')),
    -- Путь к области на целевой машине: не означает доступ ко всей ФС (§2.2).
    root_path TEXT NOT NULL DEFAULT '',
    project_id TEXT NOT NULL DEFAULT '',
    settings JSONB NOT NULL DEFAULT '{}',
    access JSONB NOT NULL DEFAULT '{}',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS execution_target_owner_idx ON public.execution_target (owner_id, registered_at DESC);
CREATE INDEX IF NOT EXISTS execution_workspace_target_idx ON public.execution_workspace (target_id);

-- Mandate: привязка к Run/Target/Workspace и жизненный цикл (§6.2–6.3).
-- Существующие мандаты (scope_kind/scope_id/limits) продолжают работать:
-- новые колонки по умолчанию пустые = старая семантика скоупа.
ALTER TABLE public.desktop_mandate ADD COLUMN IF NOT EXISTS run_id TEXT NOT NULL DEFAULT '';
ALTER TABLE public.desktop_mandate ADD COLUMN IF NOT EXISTS target_id TEXT NOT NULL DEFAULT '';
ALTER TABLE public.desktop_mandate ADD COLUMN IF NOT EXISTS workspace_id TEXT NOT NULL DEFAULT '';
ALTER TABLE public.desktop_mandate ADD COLUMN IF NOT EXISTS subject TEXT NOT NULL DEFAULT '';
ALTER TABLE public.desktop_mandate ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'authorized';
CREATE INDEX IF NOT EXISTS desktop_mandate_run_idx ON public.desktop_mandate (run_id);
