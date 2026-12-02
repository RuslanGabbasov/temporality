-- Calendar integration (docs/personal-work-os.md §6.4; audit §9): read-only
-- busy slots from the user's calendars on the «Мой день» timeline. One row
-- per connected calendar (CalDAV / Exchange EWS / ICS subscription) plus a
-- cache of the concrete events the sync pulled for the rolling window.
-- The credential is sealed with the kernel master key (workspace.SealSecret)
-- and never leaves the kernel boundary; the provider choice keeps the model
-- provider-agnostic (RFC 4791 CalDAV covers iCloud/Google/Nextcloud/Zimbra,
-- EWS covers on-prem Exchange, ICS subscriptions cover everything else).
-- Idempotent on re-run (MigrateAll).
CREATE TABLE IF NOT EXISTS public.workspace_calendar (
    id                    TEXT PRIMARY KEY,
    user_id               TEXT NOT NULL,
    name                  TEXT NOT NULL,
    provider              TEXT NOT NULL DEFAULT 'caldav',   -- caldav | ews | ics
    url                   TEXT NOT NULL DEFAULT '',
    username              TEXT NOT NULL DEFAULT '',
    auth_kind             TEXT NOT NULL DEFAULT 'basic',    -- basic | oauth2
    oauth_tenant          TEXT NOT NULL DEFAULT '',
    oauth_client_id       TEXT NOT NULL DEFAULT '',
    password_ciphertext   BYTEA,                            -- password / oauth client secret (sealed)
    password_nonce        BYTEA,
    timezone              TEXT NOT NULL DEFAULT 'UTC',
    enabled               BOOLEAN NOT NULL DEFAULT true,
    sync_interval_minutes INTEGER NOT NULL DEFAULT 15,
    last_sync_at          TIMESTAMPTZ,
    last_sync_error       TEXT NOT NULL DEFAULT '',
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_workspace_calendar_user ON public.workspace_calendar (user_id, enabled);

-- The event cache: concrete occurrences (recurring events are expanded at
-- sync time) inside the rolling window. The calendar is the source of
-- BUSY-ness only — these rows are never tasks and are never editable from
-- the organizer (§6.4 «Календарь — источник занятости, а не истина о работе»).
CREATE TABLE IF NOT EXISTS public.workspace_calendar_event (
    id           TEXT PRIMARY KEY,
    calendar_id  TEXT NOT NULL,
    uid          TEXT NOT NULL DEFAULT '',
    title        TEXT NOT NULL DEFAULT '',
    location     TEXT NOT NULL DEFAULT '',
    start_at     TIMESTAMPTZ NOT NULL,
    end_at       TIMESTAMPTZ NOT NULL,
    all_day      BOOLEAN NOT NULL DEFAULT false,
    busy         BOOLEAN NOT NULL DEFAULT true,
    recurring    BOOLEAN NOT NULL DEFAULT false,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_workspace_calendar_event_window ON public.workspace_calendar_event (start_at, end_at);
CREATE INDEX IF NOT EXISTS idx_workspace_calendar_event_cal ON public.workspace_calendar_event (calendar_id, start_at);
