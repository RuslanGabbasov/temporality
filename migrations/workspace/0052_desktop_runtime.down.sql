-- Rollback drops the Local Runtime ledger. Nodes and tool requests are
-- derived execution state: a fresh kernel simply re-registers its nodes.
DROP TABLE IF EXISTS public.desktop_tool_request;
DROP TABLE IF EXISTS public.desktop_execution_node;
