/** Транспорт раздела «Репозитории» (§20): команды Rust Core, без UI-логики. */

import { getDesktopClient } from "../../api/client";
import type { Repository, RepositoryProbe, SagaBrief } from "../../api/types";

export async function listRepositories(): Promise<Repository[]> {
  return getDesktopClient().invoke<Repository[]>("list_repositories");
}

export async function probeFolder(path: string): Promise<RepositoryProbe> {
  return getDesktopClient().invoke<RepositoryProbe>("probe_folder", { path });
}

/** Добавляет папку-репозиторий; `projectId` сразу связывает её с проектом. */
export async function addRepository(path: string, projectId?: string): Promise<Repository> {
  return getDesktopClient().invoke<Repository>("add_repository", {
    path,
    project_id: projectId ?? null,
  });
}

/** Перепривязка к проекту: пустая строка снимает связь. */
export async function linkRepository(id: string, projectId: string): Promise<Repository> {
  return getDesktopClient().invoke<Repository>("update_repository", {
    id,
    project_id: projectId,
  });
}

export async function removeRepository(id: string): Promise<void> {
  await getDesktopClient().invoke<void>("remove_repository", { id });
}

/** Эпики (саги) проекта — серверный событийный реестр. */
export async function listSagas(projectId: string): Promise<SagaBrief[]> {
  return getDesktopClient().invoke<SagaBrief[]>("list_sagas", { project_id: projectId });
}
