ALTER TABLE public.workspace_sandbox_profile
  DROP CONSTRAINT IF EXISTS workspace_sandbox_profile_runtime_mode_check;
ALTER TABLE public.workspace_sandbox_profile
  DROP COLUMN IF EXISTS runtime_mode;
