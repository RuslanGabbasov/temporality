/**
 * Транспорт рабочих сессий (§12 этап 1): команды Rust Core, без UI-логики.
 * Сессия — общее пространство команды, поэтому всё ходит на сервер.
 */

import { getDesktopClient } from "../../api/client";
import type {
  MemberChange,
  SessionGitActivity,
  SessionLinkKind,
  SessionMember,
  SessionSummary,
  WorkSession,
} from "../../api/types";

export async function listWorkSessions(options: {
  projectId?: string;
  query?: string;
  archived?: boolean;
} = {}): Promise<WorkSession[]> {
  return getDesktopClient().invoke<WorkSession[]>("list_work_sessions", {
    project_id: options.projectId ?? null,
    query: options.query ?? null,
    archived: options.archived ?? false,
  });
}

export async function createWorkSession(input: {
  title: string;
  description?: string;
  projectId?: string;
  sagaId?: string;
}): Promise<WorkSession> {
  return getDesktopClient().invoke<WorkSession>("create_work_session", {
    title: input.title,
    description: input.description ?? null,
    project_id: input.projectId ?? null,
    saga_id: input.sagaId ?? null,
  });
}

export async function getWorkSession(id: string): Promise<WorkSession> {
  return getDesktopClient().invoke<WorkSession>("get_work_session", { id });
}

export async function updateWorkSession(input: {
  id: string;
  title?: string;
  description?: string;
  projectId?: string;
  sagaId?: string;
  lastChangeSummary?: string;
}): Promise<WorkSession> {
  return getDesktopClient().invoke<WorkSession>("update_work_session", {
    id: input.id,
    title: input.title ?? null,
    description: input.description ?? null,
    project_id: input.projectId ?? null,
    saga_id: input.sagaId ?? null,
    last_change_summary: input.lastChangeSummary ?? null,
  });
}

/** Архивировать или вернуть из архива. Завершённая работа не удаляется. */
export async function archiveWorkSession(id: string, archived: boolean): Promise<WorkSession> {
  return getDesktopClient().invoke<WorkSession>("archive_work_session", { id, archived });
}

export async function deleteWorkSession(id: string): Promise<void> {
  await getDesktopClient().invoke<void>("delete_work_session", { id });
}

export async function addWorkSessionLink(id: string, kind: SessionLinkKind, refId: string): Promise<void> {
  await getDesktopClient().invoke<void>("add_work_session_link", { id, kind, ref_id: refId });
}

export async function removeWorkSessionLink(id: string, kind: SessionLinkKind, refId: string): Promise<void> {
  await getDesktopClient().invoke<void>("remove_work_session_link", { id, kind, ref_id: refId });
}

/**
 * Git-активность агентов на уровне сессии (§6.4): что агент изменил, в какой
 * рабочей копии, в какой ветке, какие коммиты создал и где упёрся в
 * конфликт. Источник — фактические git.* события журнала наблюдений.
 */
export async function sessionGitActivity(id: string): Promise<SessionGitActivity> {
  return getDesktopClient().invoke<SessionGitActivity>("session_git_activity", { id });
}

/**
 * Смысловое обобщение состояния сессии моделью (§8.1). Вывод модели отделён
 * от формальных фактов, предположения — от подтверждённого; при недоступной
 * модели возвращается честная причина, а не выдуманный текст.
 */
export async function summarizeWorkSession(id: string, model?: string): Promise<SessionSummary> {
  return getDesktopClient().invoke<SessionSummary>("summarize_work_session", {
    id,
    model: model ?? null,
  });
}

/** Участники рабочей сессии (§2.2): состав общий для команды. */
export async function listSessionMembers(id: string): Promise<SessionMember[]> {
  const rows = await getDesktopClient().invoke<SessionMember[] | null>("list_work_session_members", { id });
  return rows ?? [];
}

export async function addSessionMember(id: string, userId: string, role?: string): Promise<void> {
  await getDesktopClient().invoke("add_work_session_member", { id, user_id: userId, role: role ?? null });
}

export async function removeSessionMember(id: string, userId: string): Promise<void> {
  await getDesktopClient().invoke("remove_work_session_member", { id, user_id: userId });
}

/** Что изменили другие участники команды в сессии (§4.1). */
export async function listMemberChanges(id: string, since?: string): Promise<MemberChange[]> {
  const rows = await getDesktopClient().invoke<MemberChange[] | null>("session_member_changes", {
    id,
    since: since ?? null,
  });
  return rows ?? [];
}
