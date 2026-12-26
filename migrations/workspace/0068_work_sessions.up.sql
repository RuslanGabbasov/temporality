-- Рабочие сессии (docs/worksession-improvments.md §2, §12 этап 1).
--
-- Сессия — долговременный рабочий контекст (дни и недели), основная единица
-- работы разработчика. Над одной сессией могут работать несколько человек,
-- поэтому само состояние сессии ОБЩЕЕ и живёт на сервере: предметный контекст,
-- связанные work items, диалоги, проект и сага.
--
-- Персональное (выбранный диалог, открытая вкладка, позиция просмотра,
-- локальные пути) в базу не попадает — это свойство рабочего места конкретного
-- человека (§2.2) и хранится у него на машине.
--
-- Idempotent on re-run (MigrateAll).

CREATE TABLE IF NOT EXISTS public.workspace_work_session (
    id TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    -- Предмет работы своими словами: «исследование архитектуры синхронизации».
    description TEXT NOT NULL DEFAULT '',
    -- Проект и сага, если сессия с ними связана. Оба необязательны: сессия
    -- может быть самостоятельной исследовательской работой (§2.1).
    project_id TEXT NOT NULL DEFAULT '',
    saga_id TEXT NOT NULL DEFAULT '',
    -- Краткое резюме последнего существенного изменения — человеческим
    -- языком, а не счётчиками технических объектов (§3.1).
    last_change_summary TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_activity_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- Завершённые и неактуальные сессии уходят в архив, а не удаляются.
    archived_at TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS workspace_work_session_recent_idx
    ON public.workspace_work_session (last_activity_at DESC);

CREATE INDEX IF NOT EXISTS workspace_work_session_project_idx
    ON public.workspace_work_session (project_id, last_activity_at DESC);

-- Связи сессии с тем, что в ней лежит (§2.1): work items, диалоги, агентские
-- циклы, репозитории. Одна таблица ссылок вместо таблицы на каждый вид:
-- состав сессии меняется, и заводить миграцию под каждый новый вид нельзя.
CREATE TABLE IF NOT EXISTS public.workspace_work_session_link (
    session_id TEXT NOT NULL REFERENCES public.workspace_work_session(id) ON DELETE CASCADE,
    -- task | dialog | run | repository | checkout | environment
    kind TEXT NOT NULL,
    ref_id TEXT NOT NULL,
    added_by TEXT NOT NULL DEFAULT '',
    added_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (session_id, kind, ref_id)
);

CREATE INDEX IF NOT EXISTS workspace_work_session_link_ref_idx
    ON public.workspace_work_session_link (kind, ref_id);
