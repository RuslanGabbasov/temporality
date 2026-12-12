-- kind is additive: dropping it restores the pre-0060 mixed table, where every
-- row listed as a classic project again. The distinction lives only in code
-- (store filters) and is rebuilt by re-applying the up file.
ALTER TABLE public.workspace_project DROP COLUMN IF EXISTS kind;
