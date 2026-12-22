-- Универсальные атрибуты пользователя (ключ-значение): git-идентичность
-- (git.name/git.email) и произвольные поля, настраиваемые через справочник
-- пользователей.
ALTER TABLE workspace_user ADD COLUMN IF NOT EXISTS attributes JSONB NOT NULL DEFAULT '{}'::jsonb;
