/**
 * Транспорт раздела «Репозитории» (§20): команды Rust Core, без UI-логики.
 *
 * Две половины модели ходят разными дорогами: ОБЩИЕ репозитории проекта и
 * эпики — на сервер, ЛОКАЛЬНЫЕ копии — в конфиг приложения на этой машине.
 */

import { useEffect, useState } from "react";

import { getDesktopClient } from "../../../api/client";
import type {
  CheckoutDiff,
  CheckoutGitState,
  PatchApplyResult,
  PatchCheck,
  ProjectRepository,
  RepoWorktree,
  RepositoryCheckout,
  RepositoryProbe,
  SagaBrief,
} from "../../../api/types";

// -- общее (сервер) ---------------------------------------------------------

export async function listProjectRepositories(projectId: string): Promise<ProjectRepository[]> {
  return getDesktopClient().invoke<ProjectRepository[]>("list_project_repositories", {
    project_id: projectId,
  });
}

export async function createProjectRepository(input: {
  projectId: string;
  name: string;
  remoteUrl?: string;
  defaultBranch?: string;
  description?: string;
}): Promise<ProjectRepository> {
  return getDesktopClient().invoke<ProjectRepository>("create_project_repository", {
    project_id: input.projectId,
    name: input.name,
    remote_url: input.remoteUrl ?? "",
    default_branch: input.defaultBranch ?? "",
    description: input.description ?? "",
  });
}

export async function updateProjectRepository(input: {
  id: string;
  name?: string;
  remoteUrl?: string;
  defaultBranch?: string;
  description?: string;
}): Promise<ProjectRepository> {
  return getDesktopClient().invoke<ProjectRepository>("update_project_repository", {
    id: input.id,
    name: input.name ?? "",
    remote_url: input.remoteUrl ?? "",
    default_branch: input.defaultBranch ?? "",
    description: input.description ?? "",
  });
}

export async function deleteProjectRepository(id: string): Promise<void> {
  await getDesktopClient().invoke<void>("delete_project_repository", { id });
}

/** Эпики (саги) проекта — серверный событийный реестр. */
export async function listSagas(projectId: string): Promise<SagaBrief[]> {
  return getDesktopClient().invoke<SagaBrief[]>("list_sagas", { project_id: projectId });
}

// -- локальное (эта машина) -------------------------------------------------

export async function listCheckouts(): Promise<RepositoryCheckout[]> {
  return getDesktopClient().invoke<RepositoryCheckout[]>("list_checkouts");
}

/** Осмотр папки перед привязкой копии. */
export async function probeFolder(path: string): Promise<RepositoryProbe> {
  return getDesktopClient().invoke<RepositoryProbe>("probe_folder", { path });
}

/** Привязать к общему репозиторию его копию на этой машине. */
export async function setCheckout(repositoryId: string, path: string): Promise<RepositoryCheckout> {
  return getDesktopClient().invoke<RepositoryCheckout>("set_checkout", {
    repository_id: repositoryId,
    path,
  });
}

/** Забыть локальную копию (папка на диске остаётся). */
export async function removeCheckout(path: string): Promise<void> {
  await getDesktopClient().invoke<void>("remove_checkout", { path });
}

/** Все рабочие копии репозитория, которому принадлежит папка (§6.2). */
export async function listRepoWorktrees(path: string): Promise<RepoWorktree[]> {
  return getDesktopClient().invoke<RepoWorktree[]>("list_repo_worktrees", { path });
}

/** Diff рабочей копии (§6.3, §6.4): только чтение, ничего не меняется. */
export async function checkoutDiff(path: string, options: { staged?: boolean; file?: string } = {}): Promise<CheckoutDiff> {
  return getDesktopClient().invoke<CheckoutDiff>("checkout_diff", {
    path,
    staged: options.staged ?? false,
    file: options.file ?? null,
  });
}

/**
 * Проверка, ляжет ли патч на рабочую копию (§7.2). Ничего не меняет:
 * «До применения изменений система должна проверить совместимость с текущим
 * состоянием рабочей копии».
 */
export async function checkApplyPatch(path: string, patch: string): Promise<PatchCheck> {
  return getDesktopClient().invoke<PatchCheck>("check_apply_patch", { path, patch });
}

/**
 * Применить результат агента в рабочую копию (§7.2). Сначала та же проверка,
 * потом применение в рабочую директорию — без коммита и без `--force`.
 * Конфликт возвращается причиной, а не перезаписью чужой работы.
 */
export async function applyPatch(path: string, patch: string): Promise<PatchApplyResult> {
  return getDesktopClient().invoke<PatchApplyResult>("apply_patch", { path, patch });
}

/**
 * Состояние Git рабочей копии (§4.2, §6.3): ветка, коммит, незакоммиченные
 * изменения, отставание от удалённой ветки, конфликты. Только чтение — ни
 * `pull`, ни `fetch` здесь нет (§4.2 прямо запрещает безусловное обновление).
 */
export async function inspectCheckout(path: string): Promise<CheckoutGitState> {
  return getDesktopClient().invoke<CheckoutGitState>("inspect_checkout", { path });
}

/**
 * Домашний каталог машины: пути показываются как `~/Projects/foo` — так же, как
 * их пишет разработчик и понимает `@folder:`. Без Tauri (mock, тесты) каталога
 * нет, и пути показываются полностью — это честный фоллбэк.
 */
export function useHomeDir(): string | undefined {
  const [home, setHome] = useState<string | undefined>();
  useEffect(() => {
    let cancelled = false;
    void getDesktopClient()
      .invoke<string | null>("get_home_dir")
      .then((value) => {
        if (!cancelled && typeof value === "string" && value !== "") setHome(value);
      })
      .catch(() => undefined);
    return () => {
      cancelled = true;
    };
  }, []);
  return home;
}
