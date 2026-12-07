-- Desktop protocol `temporality.desktop/1` (docs/temporality-desktop.md §9, §13):
-- per-user notification read-state and settings (§13.3) and the autonomy
-- mandates (§9 Budget of Autonomy). Read-state rides on the derived feed's
-- stable notification keys (workNotification.ID); settings are per user with
-- per-origin (agent / workspace / supervisor) overrides; mandates carry the
-- scope, the limits map and the parent link that enforces "child is never
-- wider than its parent". Idempotent on re-run (MigrateAll).

CREATE TABLE IF NOT EXISTS public.desktop_notification_read (
    user_id TEXT NOT NULL,
    notification_key TEXT NOT NULL,
    read_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, notification_key)
);

CREATE TABLE IF NOT EXISTS public.desktop_notification_settings (
    user_id TEXT PRIMARY KEY,
    do_not_disturb BOOLEAN NOT NULL DEFAULT FALSE,
    min_native_class TEXT NOT NULL DEFAULT '',
    per_origin JSONB NOT NULL DEFAULT '{}'
);

CREATE TABLE IF NOT EXISTS public.desktop_mandate (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    scope_kind TEXT NOT NULL,
    scope_id TEXT NOT NULL,
    limits JSONB NOT NULL DEFAULT '{}',
    issued_by TEXT NOT NULL DEFAULT '',
    parent_id TEXT NOT NULL DEFAULT '',
    expires_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS desktop_mandate_user_idx
    ON public.desktop_mandate(user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS desktop_mandate_scope_idx
    ON public.desktop_mandate(scope_kind, scope_id);
CREATE INDEX IF NOT EXISTS desktop_notification_read_user_idx
    ON public.desktop_notification_read(user_id);
