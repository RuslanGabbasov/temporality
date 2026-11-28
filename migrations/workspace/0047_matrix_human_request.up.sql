ALTER TABLE public.human_request
    ADD COLUMN IF NOT EXISTS matrix_conversation_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS matrix_approval_hash TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS human_request_matrix_conversation_idx
    ON public.human_request (matrix_conversation_id)
    WHERE matrix_conversation_id <> '';

CREATE INDEX IF NOT EXISTS human_request_matrix_event_idx
    ON public.human_request (source_message_ref)
    WHERE matrix_conversation_id <> '' AND source_message_ref <> '';
