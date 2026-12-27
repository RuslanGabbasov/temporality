/**
 * Семантика отправки из композера (§5.2 контракта паритета, C-04/R-05):
 * три РАЗНЫЕ операции, которые никогда не подменяют друг друга.
 *
 * - `send_message` — сообщение в Conversation; активный Run НЕ продолжается;
 * - `add_run_instruction` — инструкция ТОЛЬКО явно выбранному активному Run;
 * - `start_run` — запуск нового Run.
 *
 * Чистые функции — решают, КАКАЯ операция выполняется и допустима ли она;
 * транспорт остаётся за вызывающим (§5.4: «успех» — только после ответа
 * сервера).
 */

export type SendMode = "message" | "instruction" | "start_run";

/** Канонические операции команд пользователя (§5.2). */
export type SendOp = "send_message" | "add_run_instruction" | "start_run";

/** Ран, которому может быть адресована инструкция. */
export interface RunTarget {
  run_id: string;
  title: string;
  project?: string;
  status: string;
}

/** Статусы Run, способные принять инструкцию (живой процесс). */
export const ACTIVE_RUN_STATUSES = new Set(["running", "started", "waiting", "blocked"]);

export function isActiveRun(run: Pick<RunTarget, "status">): boolean {
  return ACTIVE_RUN_STATUSES.has(run.status);
}

export interface SendDecision {
  op: SendOp;
  /** Адресат инструкции — только для add_run_instruction (§4.1). */
  runId?: string;
  project?: string;
}

export type SendRejection = "empty" | "no_thread" | "no_target_run" | "run_not_active";

export type SendResolution =
  | { ok: true; decision: SendDecision }
  | { ok: false; reason: SendRejection };

export interface SendRequest {
  mode: SendMode;
  threadId?: string;
  text: string;
  /** Явно выбранный адресат инструкции (id рана). */
  targetRunId?: string;
  /** Все известные раны (для проверки адресата). */
  runs: readonly RunTarget[];
}

/**
 * Решение о том, какую операцию выполнить. Ключевой инвариант C-04: сообщение
 * (даже в потоке с активным Run) никогда не превращается в инструкцию —
 * инструкция требует явного выбора рана.
 */
export function resolveSendAction(request: SendRequest): SendResolution {
  if (request.text.trim() === "") return { ok: false, reason: "empty" };
  if (request.threadId === undefined) return { ok: false, reason: "no_thread" };
  if (request.mode === "message") {
    return { ok: true, decision: { op: "send_message" } };
  }
  if (request.mode === "start_run") {
    return { ok: true, decision: { op: "start_run" } };
  }
  // Инструкция активному Run: адресат обязателен и должен быть живым —
  // мёртвому Run сервер ответил бы 409, UI не создаёт ложных ожиданий.
  const target = request.runs.find((run) => run.run_id === request.targetRunId);
  if (target === undefined || request.targetRunId === undefined) {
    return { ok: false, reason: "no_target_run" };
  }
  if (!isActiveRun(target)) {
    return { ok: false, reason: "run_not_active" };
  }
  return {
    ok: true,
    decision: { op: "add_run_instruction", runId: target.run_id, project: target.project },
  };
}

/**
 * Доступные действия остановки (R-06): прерывание хода и остановка Run —
 * РАЗНЫЕ операции с разной серверной семантикой и не заменяют друг друга.
 *
 * - `cancel_turn` — прервать текущий ход ответа (только ход conversation-
 *   движения; сервер не предоставляет отдельной операции прерывания хода Run);
 * - `stop_run` — остановить весь Run.
 */
export interface StopActions {
  canCancelTurn: boolean;
  canStopRun: boolean;
}

export interface StopRequest {
  /** Ход в полёте: "conversation" — ход диалога, "run" — модель внутри Run. */
  streamOrigin?: "conversation" | "run";
  /** Поток сам является Run (его id — id рана). */
  threadHasRun: boolean;
  /** Активный Run, привязанный к потоку (для остановки). */
  hasActiveRun: boolean;
}

/**
 * Правило доступности (R-06): «Прервать ответ» показывается только для
 * хода диалога и только когда поток не является Run — серверный маршрут
 * отмены хода для потоков-ранов небезопасен (его fallback останавливает
 * весь Run), поэтому для Run явно предлагаются только «Остановить Run» и
 * перезапуск хода. Никогда одно действие не подменяется другим.
 */
export function resolveStopActions(request: StopRequest): StopActions {
  return {
    canCancelTurn: request.streamOrigin === "conversation" && !request.threadHasRun,
    canStopRun: request.hasActiveRun,
  };
}

/**
 * Раны, связанные с потоком: сам поток — ран либо сообщения несут correlation_id
 * рана. Используется для адресации инструкций по умолчанию.
 */
export function runIdsForThread(
  threadId: string | undefined,
  messages: readonly { correlation_id?: string }[],
): string[] {
  if (threadId === undefined) return [];
  const ids = new Set<string>();
  for (const message of messages) {
    const id = message.correlation_id ?? "";
    if (id !== "") ids.add(id);
  }
  return [...ids];
}

/**
 * Раны, запущенные из сообщений потока: ядро кладёт id запущенного рана в
 * linked_task_ids исходного сообщения (desktopConversationLinks предпочитает
 * RunID, а не TaskID). Это и есть настоящая связь «сообщение → рана»: в
 * correlation_id обычных сообщений разговора стоит id РАЗГОВОРА, поэтому по
 * нему ран к треду не привязать.
 */
export function linkedRunIds(
  messages: readonly { linked_task_ids?: readonly string[] }[],
): string[] {
  const ids = new Set<string>();
  for (const message of messages) {
    for (const id of message.linked_task_ids ?? []) {
      if (id !== "") ids.add(id);
    }
  }
  return [...ids];
}
