-- Revert the calendar integration: the event cache and the connections.
DROP TABLE IF EXISTS public.workspace_calendar_event;
DROP TABLE IF EXISTS public.workspace_calendar;
