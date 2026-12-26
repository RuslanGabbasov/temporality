-- Репозитории проекта (docs/temporality-desktop.md §20): у проекта несколько
-- репозиториев, и они ОБЩИЕ для команды — каноническая запись живёт на
-- сервере, а не в конфиге машины разработчика. Локально у каждого лежит
-- только его копия (checkout): путь, ветка и разрешение локального
-- исполнения — это личное дело машины, а не свойство репозитория.
-- Idempotent on re-run (MigrateAll).

CREATE TABLE IF NOT EXISTS public.workspace_repository (
    id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL,
    name TEXT NOT NULL,
    -- Канонический адрес репозитория (git remote): по нему разработчик
    -- узнаёт свою копию, и он одинаков у всех в команде.
    remote_url TEXT NOT NULL DEFAULT '',
    default_branch TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS workspace_repository_project_idx
    ON public.workspace_repository (project_id, name);

-- Один и тот же remote в проекте не заводится дважды: у проекта несколько
-- репозиториев, но канонический адрес у каждого один.
CREATE UNIQUE INDEX IF NOT EXISTS workspace_repository_project_remote_idx
    ON public.workspace_repository (project_id, remote_url)
    WHERE remote_url <> '';
