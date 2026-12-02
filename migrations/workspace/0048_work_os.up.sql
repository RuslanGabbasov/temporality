-- Personal Work OS (docs/personal-work-os.md; audit and contract in
-- docs/personal-work-os-audit.md): the one activity model for personal and
-- shared work. The GTD todo table grows into work_task (statuses, priorities,
-- deadlines, scheduling, projects, sagas, context and source references) and
-- gains satellites: participants, dependencies, a change history and the
-- supervisor inbox of incoming proposals. workspace_project gains the minimal
-- personal-work fields (owner, status, tags, context, related projects).
--
-- Idempotent on re-run (MigrateAll): renames are guarded by to_regclass /
-- information_schema checks, every ADD COLUMN carries IF NOT EXISTS, and the
-- backfills only touch rows whose target is still empty/default.

-- user_todo -> work_task (guarded rename; the table exists via 0040).
DO $$
BEGIN
    IF to_regclass('public.user_todo') IS NOT NULL AND to_regclass('public.work_task') IS NULL THEN
        ALTER TABLE public.user_todo RENAME TO work_task;
    END IF;
END $$;

-- text -> title, note -> description: the task vocabulary of the model.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM information_schema.columns
               WHERE table_schema = 'public' AND table_name = 'work_task' AND column_name = 'text')
       AND NOT EXISTS (SELECT 1 FROM information_schema.columns
                       WHERE table_schema = 'public' AND table_name = 'work_task' AND column_name = 'title') THEN
        ALTER TABLE public.work_task RENAME COLUMN text TO title;
    END IF;
    IF EXISTS (SELECT 1 FROM information_schema.columns
               WHERE table_schema = 'public' AND table_name = 'work_task' AND column_name = 'note')
       AND NOT EXISTS (SELECT 1 FROM information_schema.columns
                       WHERE table_schema = 'public' AND table_name = 'work_task' AND column_name = 'description') THEN
        ALTER TABLE public.work_task RENAME COLUMN note TO description;
    END IF;
END $$;

-- New model fields. Legacy columns (user_id, grp, due, return_grp) stay as the
-- compat surface of the todo adapters (docs/personal-work-os-audit.md §2.1).
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS owner_id TEXT NOT NULL DEFAULT '';
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS created_by TEXT NOT NULL DEFAULT '';
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS intent TEXT NOT NULL DEFAULT '';
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'inbox';
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS priority TEXT NOT NULL DEFAULT 'medium';
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS deadline TIMESTAMPTZ;
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS deadline_type TEXT NOT NULL DEFAULT 'none';
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS scheduled_start TIMESTAMPTZ;
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS scheduled_end TIMESTAMPTZ;
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS estimated_minutes INTEGER;
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS actual_minutes INTEGER;
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS project_id TEXT NOT NULL DEFAULT '';
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS saga_id TEXT NOT NULL DEFAULT '';
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS parent_task_id TEXT NOT NULL DEFAULT '';
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS tags TEXT[] NOT NULL DEFAULT '{}';
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS context_refs JSONB NOT NULL DEFAULT '[]';
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS source_refs JSONB NOT NULL DEFAULT '[]';
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS expectation JSONB;
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS delegation JSONB;
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS completed_at TIMESTAMPTZ;

-- Backfills (guarded: empty target only, so re-runs never clobber user data).
UPDATE public.work_task SET owner_id = user_id WHERE owner_id = '' AND user_id <> '';
UPDATE public.work_task SET created_by = user_id WHERE created_by = '' AND user_id <> '';
UPDATE public.work_task SET status = CASE grp
    WHEN 'next' THEN 'ready'
    WHEN 'waiting' THEN 'waiting'
    WHEN 'someday' THEN 'ready'
    WHEN 'done' THEN 'done'
    ELSE 'inbox'
END WHERE status = 'inbox' AND grp <> 'inbox';
UPDATE public.work_task SET deadline = due::timestamptz WHERE deadline IS NULL AND due IS NOT NULL;
UPDATE public.work_task SET deadline_type = 'target'
WHERE deadline_type = 'none' AND deadline IS NOT NULL;
UPDATE public.work_task SET completed_at = updated_at WHERE completed_at IS NULL AND status = 'done';

CREATE INDEX IF NOT EXISTS idx_work_task_owner_status ON public.work_task (owner_id, status, sort);
CREATE INDEX IF NOT EXISTS idx_work_task_deadline ON public.work_task (owner_id, deadline);
CREATE INDEX IF NOT EXISTS idx_work_task_project ON public.work_task (project_id) WHERE project_id <> '';
CREATE INDEX IF NOT EXISTS idx_work_task_saga ON public.work_task (saga_id) WHERE saga_id <> '';

-- Task participants (docs/personal-work-os.md §4.3): one owner on the task row,
-- extra people with a function. MVP roles: owner, contributor, reviewer.
CREATE TABLE IF NOT EXISTS public.work_task_participant (
    task_id    TEXT NOT NULL,
    user_id    TEXT NOT NULL,
    role       TEXT NOT NULL DEFAULT 'contributor',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_by TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (task_id, user_id, role)
);

-- Task dependencies (§4.4): blocks/depends_on/related/duplicate between tasks;
-- parent/child lives on work_task.parent_task_id.
CREATE TABLE IF NOT EXISTS public.work_task_dependency (
    task_id        TEXT NOT NULL,
    linked_task_id TEXT NOT NULL,
    kind           TEXT NOT NULL DEFAULT 'related',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_by     TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (task_id, linked_task_id, kind)
);
CREATE INDEX IF NOT EXISTS idx_work_task_dep_linked ON public.work_task_dependency (linked_task_id);

-- Change history (§8, §11.3): every meaningful mutation appends an event, so
-- «why does this task exist and what changed» is reconstructable.
CREATE TABLE IF NOT EXISTS public.work_task_event (
    id         BIGSERIAL PRIMARY KEY,
    task_id    TEXT NOT NULL,
    actor      TEXT NOT NULL DEFAULT '',
    kind       TEXT NOT NULL,
    payload    JSONB NOT NULL DEFAULT '{}',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_work_task_event_task ON public.work_task_event (task_id, created_at DESC);

-- Supervisor inbox (§3.3, §11.4): incoming objects awaiting a human decision.
-- The original text survives every outcome; the async analysis states are
-- processing -> proposal_ready | needs_clarification | failed.
CREATE TABLE IF NOT EXISTS public.work_inbox_item (
    id              TEXT PRIMARY KEY,
    user_id         TEXT NOT NULL,
    text            TEXT NOT NULL,
    classification  TEXT NOT NULL DEFAULT '',
    state           TEXT NOT NULL DEFAULT 'processing',
    source_kind     TEXT NOT NULL DEFAULT 'user',
    source_ref      TEXT NOT NULL DEFAULT '',
    source_title    TEXT NOT NULL DEFAULT '',
    group_key       TEXT NOT NULL DEFAULT '',
    proposal        JSONB,
    applied_task_id TEXT NOT NULL DEFAULT '',
    error           TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    decided_at      TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_work_inbox_user_state ON public.work_inbox_item (user_id, state, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_work_inbox_group ON public.work_inbox_item (user_id, group_key) WHERE group_key <> '';

-- workspace_project gains the personal-work context (§4.2): owner, lifecycle
-- status, tags, context references and related projects. Defaults keep every
-- existing component unaffected. Participants are workspace_project_member.
ALTER TABLE public.workspace_project ADD COLUMN IF NOT EXISTS owner_id TEXT NOT NULL DEFAULT '';
ALTER TABLE public.workspace_project ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'active';
ALTER TABLE public.workspace_project ADD COLUMN IF NOT EXISTS tags TEXT[] NOT NULL DEFAULT '{}';
ALTER TABLE public.workspace_project ADD COLUMN IF NOT EXISTS context_refs JSONB NOT NULL DEFAULT '[]';
ALTER TABLE public.workspace_project ADD COLUMN IF NOT EXISTS related_projects JSONB NOT NULL DEFAULT '[]';
