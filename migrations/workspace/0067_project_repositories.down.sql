-- Откат репозиториев проекта (§20): удалить реестр общих репозиториев.

DROP INDEX IF EXISTS public.workspace_repository_project_remote_idx;
DROP INDEX IF EXISTS public.workspace_repository_project_idx;
DROP TABLE IF EXISTS public.workspace_repository;
