-- Team OS (docs/team-os.md §17, этапы 2–7): the server-side model of team
-- work on top of the Personal Work OS tables (0048). New entities are
-- additive: goals (metadata source of truth; the saga stays the execution
-- view), stages, discussions, the unified activity feed, budget limits and
-- the explicit workspace membership roster. human_request gains the Team OS
-- object context (goal/task/artifact); work_task gains the goal and stage
-- links; workspace_artifact_annotation gains a resolution state.
--
-- Idempotent on re-run (MigrateAll): every ADD COLUMN carries IF NOT EXISTS
-- and every CREATE TABLE / CREATE INDEX carries IF NOT EXISTS.

-- Goals (§5): expected results with an owner, achievement criteria, deadline,
-- priority and a defined progress source. progress_kind decides how progress
-- is computed server-side: criteria (weighted criterion share), tasks (share
-- of done linked tasks) or manual (the stored value). saga_id links the goal
-- to its execution-side saga — the journal stays the source of execution
-- state, this row is the source of goal metadata.
CREATE TABLE IF NOT EXISTS public.work_goal (
    id              TEXT PRIMARY KEY,
    project_id      TEXT NOT NULL DEFAULT '',
    parent_goal_id  TEXT NOT NULL DEFAULT '',
    saga_id         TEXT NOT NULL DEFAULT '',
    title           TEXT NOT NULL,
    description     TEXT NOT NULL DEFAULT '',
    owner_id        TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'draft',
    priority        TEXT NOT NULL DEFAULT 'medium',
    due_at          TIMESTAMPTZ,
    progress_kind   TEXT NOT NULL DEFAULT 'criteria',
    progress        DOUBLE PRECISION,
    criteria        JSONB NOT NULL DEFAULT '[]',
    created_by      TEXT NOT NULL DEFAULT '',
    archived        BOOLEAN NOT NULL DEFAULT FALSE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_work_goal_project ON public.work_goal (project_id, status) WHERE archived = FALSE;
CREATE INDEX IF NOT EXISTS idx_work_goal_owner ON public.work_goal (owner_id) WHERE owner_id <> '';
CREATE INDEX IF NOT EXISTS idx_work_goal_saga ON public.work_goal (saga_id) WHERE saga_id <> '';

-- Stages (§8): optional ordered phases of a workspace or goal. A workspace
-- without stages stays a valid workspace — stages are never mandatory.
CREATE TABLE IF NOT EXISTS public.work_stage (
    id             TEXT PRIMARY KEY,
    project_id     TEXT NOT NULL,
    goal_id        TEXT NOT NULL DEFAULT '',
    title          TEXT NOT NULL,
    description    TEXT NOT NULL DEFAULT '',
    position       INTEGER NOT NULL DEFAULT 0,
    status         TEXT NOT NULL DEFAULT 'planned',
    entry_criteria JSONB NOT NULL DEFAULT '[]',
    exit_criteria  JSONB NOT NULL DEFAULT '[]',
    starts_at      TIMESTAMPTZ,
    ends_at        TIMESTAMPTZ,
    created_by     TEXT NOT NULL DEFAULT '',
    archived       BOOLEAN NOT NULL DEFAULT FALSE,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_work_stage_project ON public.work_stage (project_id, position) WHERE archived = FALSE;
CREATE INDEX IF NOT EXISTS idx_work_stage_goal ON public.work_stage (goal_id) WHERE goal_id <> '';

-- Task links into the Team OS graph: goal and stage columns on work_task.
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS goal_id TEXT NOT NULL DEFAULT '';
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS stage_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_work_task_goal ON public.work_task (goal_id) WHERE goal_id <> '';
CREATE INDEX IF NOT EXISTS idx_work_task_stage ON public.work_task (stage_id) WHERE stage_id <> '';

-- Workspace members (§4.2): the explicit roster of a shared work context.
-- Roles: admin (manage the workspace), member, viewer. The project owner is
-- always a member by definition and keeps an implicit admin power.
CREATE TABLE IF NOT EXISTS public.work_project_member (
    project_id TEXT NOT NULL,
    user_id    TEXT NOT NULL,
    role       TEXT NOT NULL DEFAULT 'member',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_by TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (project_id, user_id)
);
CREATE INDEX IF NOT EXISTS idx_work_project_member_user ON public.work_project_member (user_id);

-- Discussions (§9): subject threads bound to a workspace object. Messages
-- are append-only; closing a thread stops new messages but keeps history.
CREATE TABLE IF NOT EXISTS public.work_discussion (
    id          TEXT PRIMARY KEY,
    project_id  TEXT NOT NULL DEFAULT '',
    goal_id     TEXT NOT NULL DEFAULT '',
    task_id     TEXT NOT NULL DEFAULT '',
    artifact_id TEXT NOT NULL DEFAULT '',
    title       TEXT NOT NULL,
    state       TEXT NOT NULL DEFAULT 'open',
    created_by  TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    closed_at   TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_work_discussion_project ON public.work_discussion (project_id, state, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_work_discussion_task ON public.work_discussion (task_id) WHERE task_id <> '';
CREATE INDEX IF NOT EXISTS idx_work_discussion_goal ON public.work_discussion (goal_id) WHERE goal_id <> '';
CREATE INDEX IF NOT EXISTS idx_work_discussion_artifact ON public.work_discussion (artifact_id) WHERE artifact_id <> '';

CREATE TABLE IF NOT EXISTS public.work_discussion_message (
    id            BIGSERIAL PRIMARY KEY,
    discussion_id TEXT NOT NULL,
    author_id     TEXT NOT NULL DEFAULT '',
    author_kind   TEXT NOT NULL DEFAULT 'human',
    body          TEXT NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_work_discussion_message ON public.work_discussion_message (discussion_id, id DESC);

-- Unified activity feed (§10): one chronology of Team OS events. Rows are
-- written by the same server paths that mutate the objects (and mirrored
-- from work_task_event), so the feed stays consistent with its sources and
-- rebuildable from them.
CREATE TABLE IF NOT EXISTS public.work_activity (
    id            BIGSERIAL PRIMARY KEY,
    kind          TEXT NOT NULL,
    actor         TEXT NOT NULL DEFAULT '',
    actor_kind    TEXT NOT NULL DEFAULT 'human',
    project_id    TEXT NOT NULL DEFAULT '',
    goal_id       TEXT NOT NULL DEFAULT '',
    task_id       TEXT NOT NULL DEFAULT '',
    artifact_id   TEXT NOT NULL DEFAULT '',
    discussion_id TEXT NOT NULL DEFAULT '',
    run_id        TEXT NOT NULL DEFAULT '',
    summary       TEXT NOT NULL DEFAULT '',
    payload       JSONB NOT NULL DEFAULT '{}',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_work_activity_project ON public.work_activity (project_id, id DESC) WHERE project_id <> '';
CREATE INDEX IF NOT EXISTS idx_work_activity_goal ON public.work_activity (goal_id, id DESC) WHERE goal_id <> '';
CREATE INDEX IF NOT EXISTS idx_work_activity_task ON public.work_activity (task_id, id DESC) WHERE task_id <> '';
CREATE INDEX IF NOT EXISTS idx_work_activity_kind ON public.work_activity (kind, id DESC);

-- Budget limits (§12.3): the planned constraint, deliberately separate from
-- the actual spend the cost journal carries. scope_kind: workspace | goal |
-- task; period_kind: total | day | month. on_exceed: warn | pause | ask.
CREATE TABLE IF NOT EXISTS public.work_budget (
    id                 TEXT PRIMARY KEY,
    scope_kind         TEXT NOT NULL,
    scope_id           TEXT NOT NULL,
    limit_usd          NUMERIC(14,2),
    limit_tokens       BIGINT,
    period_kind        TEXT NOT NULL DEFAULT 'total',
    owner_id           TEXT NOT NULL DEFAULT '',
    warn_threshold_pct INTEGER NOT NULL DEFAULT 80,
    on_exceed          TEXT NOT NULL DEFAULT 'warn',
    created_by         TEXT NOT NULL DEFAULT '',
    archived           BOOLEAN NOT NULL DEFAULT FALSE,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_work_budget_scope ON public.work_budget (scope_kind, scope_id) WHERE archived = FALSE;

-- Task ↔ artifact links (§13): the explicit work_task side of the relation
-- (workspace_artifact carries project_id and saga_id; the per-task link lives
-- here so the artifact table keeps its execution semantics).
CREATE TABLE IF NOT EXISTS public.work_task_artifact (
    task_id     TEXT NOT NULL,
    artifact_id TEXT NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_by  TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (task_id, artifact_id)
);
CREATE INDEX IF NOT EXISTS idx_work_task_artifact_artifact ON public.work_task_artifact (artifact_id);

-- HITL context (§11.2): human_request already carries run_id and project_id
-- (the workspace); goal/task/artifact references complete the Team OS context.
ALTER TABLE public.human_request ADD COLUMN IF NOT EXISTS goal_id TEXT NOT NULL DEFAULT '';
ALTER TABLE public.human_request ADD COLUMN IF NOT EXISTS task_id TEXT NOT NULL DEFAULT '';
ALTER TABLE public.human_request ADD COLUMN IF NOT EXISTS artifact_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_human_request_task ON public.human_request (task_id) WHERE task_id <> '';
CREATE INDEX IF NOT EXISTS idx_human_request_goal ON public.human_request (goal_id) WHERE goal_id <> '';

-- Annotation resolution state (§13: «изменить его состояние»): a resolved
-- annotation keeps its text but leaves the review queue. The creator or an
-- operator resolves; NULL resolved_at = open.
ALTER TABLE public.workspace_artifact_annotation ADD COLUMN IF NOT EXISTS resolved BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE public.workspace_artifact_annotation ADD COLUMN IF NOT EXISTS resolved_by TEXT NOT NULL DEFAULT '';
ALTER TABLE public.workspace_artifact_annotation ADD COLUMN IF NOT EXISTS resolved_at TIMESTAMPTZ;
