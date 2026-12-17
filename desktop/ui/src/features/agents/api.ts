/**
 * Шлюз Agent Workspace к Rust Core (§11.3): UI обращается только к командам
 * транспорта. Если команда ещё не реализована (dev/mock-режим), применяется
 * локальный фолбэк, чтобы экраны оставались рабочими до подключения сервера.
 */

import { getDesktopClient, isMockMode } from "../../api/client";
import type {
  Agent,
  AgentActivity,
  AgentRun,
  AgentRunActivity,
  AgentRunDetail,
  AgentTask,
  Artifact,
  ArtifactAnnotation,
  ArtifactReviewCommand,
  ArtifactReviewState,
  CancelTurnResult,
  DialogMessage,
  RunOpResult,
  SendMessageCommand,
  StartRunCommand,
  StartedRun,
  UpdateArtifactCommand,
} from "../../api/types";
import { previewKind } from "../../shared";
import { utf8ToBase64 } from "../../api/base64";
import { demoArtifacts } from "./fixtures";
import { t } from "../../i18n";

export async function loadAgentTasks(): Promise<AgentTask[]> {
  return (await getDesktopClient().invoke<AgentTask[]>("list_agent_tasks")) ?? [];
}

export async function loadDialog(agentTaskId: string): Promise<DialogMessage[]> {
  return (
    (await getDesktopClient().invoke<DialogMessage[]>("list_dialog", {
      agentTaskId,
      agent_task_id: agentTaskId,
    })) ?? []
  );
}

export async function loadActivity(): Promise<AgentActivity[]> {
  return (await getDesktopClient().invoke<AgentActivity[]>("list_agent_activity")) ?? [];
}

/** Фоновые раны пользователя из журнала наблюдений (в т.ч. conversation-запуски). */
export async function loadAgentRuns(): Promise<AgentRun[]> {
  return (await getDesktopClient().invoke<AgentRun[]>("list_agent_runs")) ?? [];
}

/** Карточка фонового рана: статус, итог и компактный трейс. */
export async function loadAgentRunDetail(runId: string): Promise<AgentRunDetail | null> {
  try {
    return (await getDesktopClient().invoke<AgentRunDetail>("get_agent_run", { runId, run_id: runId })) ?? null;
  } catch {
    return null;
  }
}

/** Activity UI карточки рана (docs/agent-observability.md §4.3): снапшот и
 * события Unified Activity Protocol из журнала наблюдений. */
export async function loadAgentRunActivity(runId: string): Promise<AgentRunActivity | null> {
  try {
    return (await getDesktopClient().invoke<AgentRunActivity>("get_agent_run_activity", { runId, run_id: runId })) ?? null;
  } catch {
    return null;
  }
}

/** Каталог агентов: выбор собеседника нового диалога. */
export async function loadAgents(): Promise<Agent[]> {
  try {
    return (await getDesktopClient().invoke<Agent[]>("list_agents")) ?? [];
  } catch {
    return [];
  }
}

/** Список артефактов; демо-фикстуры — только в mock-режиме разработки. */
export async function loadArtifacts(): Promise<Artifact[]> {
  try {
    const artifacts = (await getDesktopClient().invoke<Artifact[]>("list_artifacts")) ?? [];
    return artifacts.length === 0 && isMockMode() ? demoArtifacts() : artifacts;
  } catch {
    return isMockMode() ? demoArtifacts() : [];
  }
}

/** Полный артефакт с телом документа для предпросмотра (сервер отдаёт content только в GET по id). */
export async function loadArtifact(id: string): Promise<Artifact | null> {
  try {
    return (
      (await getDesktopClient().invoke<Artifact>("get_artifact", {
        artifactId: id,
        artifact_id: id,
      })) ?? null
    );
  } catch {
    // Демо-фикстуры — только в mock-режиме разработки.
    return isMockMode() ? (demoArtifacts().find((artifact) => artifact.id === id) ?? null) : null;
  }
}

/**
 * Отправка сообщения в диалог (§6.2). Возвращает ответ агента (или `null`,
 * если транспорт вернул только подтверждение отправки).
 */
export async function sendMessage(cmd: SendMessageCommand): Promise<DialogMessage | null> {
  try {
    return await getDesktopClient().invoke<DialogMessage>("send_message", { cmd });
  } catch {
    // Команда недоступна (dev/mock): фиксируем обмен локальной заглушкой.
    return {
      id: `local-${Date.now()}`,
      role: "agent",
      content: t("agents.localStub"),
      created_at: new Date().toISOString(),
      done: true,
      attachment_ids: [],
      linked_task_ids: [],
    };
  }
}

/**
 /** Остановка текущей генерации или операции потока (§4.6/§9.2 плана UX):
 * ход conversation-движка или ран. «finished» — в полёте ничего нет (сервер
 * честно ответил), «failed» — состояние неизвестно (связь/команда).
 */
export type CancelOutcome = "stopped" | "finished" | "failed";

export async function cancelOperation(agentTaskId: string, messageId: string): Promise<CancelOutcome> {
  try {
    const cancelled = await getDesktopClient().invoke<boolean>("cancel_agent_task", {
      taskId: agentTaskId,
      task_id: agentTaskId,
      messageId,
      message_id: messageId,
    });
    return cancelled ? "stopped" : "finished";
  } catch {
    return "failed";
  }
}

// -------------------------------------------------------------------------
// Операции жизненного цикла Run (§5.2 контракта паритета, C-04/R-04..R-06)
// -------------------------------------------------------------------------

/**
 * Инструкция активному Run (R-05): `add_run_instruction` → серверный маршрут
 * run.note (сигнал kernel.user_note). Отдельная операция от send_message;
 * `stale` — Run уже терминален, инструкция не применима (§5.4).
 */
export async function addRunInstruction(
  runId: string,
  project: string,
  text: string,
  messageId: string,
): Promise<RunOpResult> {
  return await getDesktopClient().invoke<RunOpResult>("add_run_instruction", {
    runId,
    run_id: runId,
    project,
    text,
    messageId,
    message_id: messageId,
  });
}

/**
 * Перезапуск зависшего хода живого Run (R-04): `continue_run` → серверный
 * маршрут run.nudge (kernel.nudge: отмена вызова модели в полёте + повтор
 * хода). `stale`/`already_gone` — честный ответ сервера, не «успех».
 */
export async function continueRunTurn(runId: string, project: string, turn = 0): Promise<RunOpResult> {
  return await getDesktopClient().invoke<RunOpResult>("continue_run", {
    runId,
    run_id: runId,
    project,
    turn,
  });
}

/**
 * Новый Run (C-04/R-04): `start_run` — та же серверная операция, что web
 * launchRun/«Продолжить»; для существующей задачи сервер сам подставляет
 * хвост прерванного прошлого запуска (PriorTail).
 */
export async function startRun(cmd: StartRunCommand): Promise<StartedRun> {
  return await getDesktopClient().invoke<StartedRun>("start_run", { cmd });
}

/** Остановка ВСЕГО Run (R-07): сервер подтверждает `cancel_requested`. */
export async function stopRun(runId: string, project: string): Promise<RunOpResult> {
  return await getDesktopClient().invoke<RunOpResult>("stop_run", {
    runId,
    run_id: runId,
    project,
  });
}

/**
 * Прерывание текущего хода ответа (R-06): только ход conversation-движка,
 * Run не останавливается. `not_in_flight` — ход уже завершился.
 */
export async function cancelTurn(agentTaskId: string, messageId: string): Promise<CancelTurnResult> {
  return await getDesktopClient().invoke<CancelTurnResult>("cancel_turn", {
    agentTaskId,
    agent_task_id: agentTaskId,
    messageId,
    message_id: messageId,
  });
}

/** Удаление артефакта со всеми версиями (§11). Сервер — источник истины. */
export async function deleteArtifact(artifactId: string): Promise<boolean> {
  try {
    await getDesktopClient().invoke("delete_artifact", {
      artifactId,
      artifact_id: artifactId,
    });
    return true;
  } catch {
    return false;
  }
}

/**
 * Удаление диалога из списка (§3.2): conversation удаляется, история
 * ранов архивируется сервером. Возвращает false при ошибке.
 */
export async function deleteDialog(agentTaskId: string): Promise<boolean> {
  try {
    await getDesktopClient().invoke("delete_dialog", {
      agentTaskId,
      agent_task_id: agentTaskId,
      threadId: agentTaskId,
      thread_id: agentTaskId,
    });
    return true;
  } catch {
    return false;
  }
}

/** Замечания к фрагментам артефакта (§6.4): сервер — источник истины; ошибки
 *  не маскируются пустыми списками (§2.4) — они пробрасываются вызывающему. */
export interface AnnotationInput {
  version: number;
  start_offset: number;
  end_offset: number;
  kind: ArtifactAnnotation["kind"];
  quote: string;
  replacement?: string;
  comment?: string;
}

export async function loadAnnotations(artifactId: string, version: number): Promise<ArtifactAnnotation[]> {
  return (
    (await getDesktopClient().invoke<ArtifactAnnotation[]>("list_artifact_annotations", {
      artifactId,
      artifact_id: artifactId,
      version,
    })) ?? []
  );
}

export async function addAnnotation(artifactId: string, input: AnnotationInput): Promise<ArtifactAnnotation> {
  return await getDesktopClient().invoke<ArtifactAnnotation>("add_artifact_annotation", {
    artifactId,
    artifact_id: artifactId,
    version: input.version,
    start_offset: input.start_offset,
    startOffset: input.start_offset,
    end_offset: input.end_offset,
    endOffset: input.end_offset,
    kind: input.kind,
    quote: input.quote,
    replacement: input.replacement ?? "",
    comment: input.comment ?? "",
  });
}

export async function deleteAnnotation(artifactId: string, annotationId: string): Promise<void> {
  await getDesktopClient().invoke("delete_artifact_annotation", {
    artifactId,
    artifact_id: artifactId,
    annotationId,
    annotation_id: annotationId,
  });
}

/** Локальное применение решения по артефакту (фолбэк dev/mock-режима). */
export function applyReview(
  artifact: Artifact,
  action: ArtifactReviewCommand["action"],
): Artifact {
  const state: Record<ArtifactReviewCommand["action"], ArtifactReviewState> = {
    approve: "approved",
    reject: "rejected",
    request_changes: "changes_requested",
  };
  return { ...artifact, review_state: state[action] };
}

/** Решение по артефакту (§6.4): approve / reject / request_changes. */
export async function reviewArtifact(cmd: ArtifactReviewCommand): Promise<Artifact | null> {
  try {
    return await getDesktopClient().invoke<Artifact>("review_artifact", { cmd });
  } catch {
    return null; // вызывающий применяет applyReview локально
  }
}

/** Правка артефакта (§6.4): черновик на месте, approved → новая редакция. */
export async function updateArtifact(cmd: UpdateArtifactCommand): Promise<Artifact | null> {
  try {
    return (await getDesktopClient().invoke<Artifact>("update_artifact", { cmd })) ?? null;
  } catch {
    return null;
  }
}

/**
 * Сохранение артефакта файлом (в «Загрузки»): текст — utf-8,
 * изображения и бинарные вложения — их base64 как есть.
 */
/**
 * Имя файла артефакта для сохранения: заголовок + корректное расширение по
 * типу содержимого (без расширения файл «не работает» — не открывается
 * ассоциацией и теряется в «Загрузках»).
 */
export function artifactFileName(artifact: Artifact): string {
  const title = artifact.title.trim() || artifact.id;
  if (/\.[A-Za-z0-9]{1,8}$/.test(title)) return title;
  const { kind, mime } = previewKind(artifact.mime_type, artifact.title);
  const ext =
    kind === "markdown"
      ? ".md"
      : kind === "text"
        ? mime.includes("json")
          ? ".json"
          : mime.includes("yaml")
            ? ".yaml"
            : ".txt"
        : kind === "image"
          ? mime.includes("jpeg")
            ? ".jpg"
            : mime.includes("webp")
              ? ".webp"
              : ".png"
          : ".bin";
  return title + ext;
}

/**
 * Сохранение артефакта в «Загрузки». Ошибка не проглатывается: причина
 * возвращается вызывающему и показывается пользователю (§6.5).
 */
export async function downloadArtifact(artifact: Artifact, content: string): Promise<string> {
  const { kind } = previewKind(artifact.mime_type, artifact.title);
  const data = kind === "markdown" || kind === "text" ? utf8ToBase64(content) : content;
  const path = await getDesktopClient().invoke<string>("save_artifact_file", {
    name: artifactFileName(artifact),
    data_base64: data,
    dataBase64: data,
  });
  return path ?? "";
}

/**
 * Текст версии для просмотра и сравнения: реальное тело (content), для
 * текущей версии — тело артефакта, иначе summary (старые данные без content).
 */
export function versionContent(artifact: Artifact, versionId: string): string {
  const version = (artifact.versions ?? []).find((v) => v.id === versionId);
  if (version?.content !== undefined) return version.content;
  if (versionId === artifact.current_version && artifact.content !== undefined) return artifact.content;
  return version?.summary ?? "";
}

/**
 * Номер показанной версии для замечаний: из строк версий, а если их нет
 * (старый сервер, артефакты без строк) — из current_version ("v3" → 3).
 * Замечания привязаны к номеру версии; пустой список строк версий не должен
 * молча отключать меню выделения — иначе у рецензента «не работает» весь
 * флоу при живом документе.
 */
export function displayedVersion(artifact: Artifact, versionId: string): number | undefined {
  const version = (artifact.versions ?? []).find((v) => v.id === versionId);
  if (version !== undefined) return version.version;
  if (versionId === artifact.current_version) {
    const parsed = /^v(\d+)$/.exec(versionId);
    if (parsed !== null) return Number(parsed[1]);
  }
  return undefined;
}
