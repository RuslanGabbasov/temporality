-- Участники рабочей сессии (docs/worksession-improvments.md §2.2, §13).
--
-- «Над одной сессией могут работать несколько человек. Общими являются:
-- предметный контекст; связанные work items; репозитории и результаты
-- агентской работы; диалоги и история взаимодействия; принятые решения;
-- состояние агентских циклов; запросы, ожидающие участия человека.»
--
-- Участие — явное и общее: состав сессии виден всем её участникам, а не
-- выводится из того, кто последним что-то трогал. Персональное рабочее место
-- (выбранный диалог, позиция просмотра, локальные пути) по-прежнему живёт на
-- машине человека и сюда не попадает.
--
-- Idempotent on re-run (MigrateAll).

CREATE TABLE IF NOT EXISTS public.workspace_work_session_member (
    session_id TEXT NOT NULL REFERENCES public.workspace_work_session(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL,
    -- Роль участника: owner (создал сессию) | member (работает над ней).
    role TEXT NOT NULL DEFAULT 'member',
    added_by TEXT NOT NULL DEFAULT '',
    added_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (session_id, user_id)
);

CREATE INDEX IF NOT EXISTS workspace_work_session_member_user_idx
    ON public.workspace_work_session_member (user_id);
