-- Runtime mode selector (docs/sysbox-sandbox.md §3.1): every sandbox profile
-- picks its OCI runtime contour — 'standard' (classic Docker container) or
-- 'sysbox' (system container with an inner Docker Engine). Pre-existing rows
-- keep their behavior untouched: the default is 'standard' and no data
-- migration runs — existing sandboxes are never auto-converted (§12).
ALTER TABLE public.workspace_sandbox_profile
  ADD COLUMN IF NOT EXISTS runtime_mode TEXT NOT NULL DEFAULT 'standard';

DO $$
BEGIN
  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
    WHERE conname = 'workspace_sandbox_profile_runtime_mode_check'
  ) THEN
    ALTER TABLE public.workspace_sandbox_profile
      ADD CONSTRAINT workspace_sandbox_profile_runtime_mode_check
      CHECK (runtime_mode IN ('standard', 'sysbox'));
  END IF;
END $$;
