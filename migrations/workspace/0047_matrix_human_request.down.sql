DROP INDEX IF EXISTS public.human_request_matrix_event_idx;
DROP INDEX IF EXISTS public.human_request_matrix_conversation_idx;

ALTER TABLE public.human_request
    DROP COLUMN IF EXISTS matrix_approval_hash,
    DROP COLUMN IF EXISTS matrix_conversation_id;
