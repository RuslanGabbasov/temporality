/**
 * Логические потоки изменений рабочей сессии (docs/worksessions.md §5, §6).
 *
 * «Логический поток изменений — это группа изменений, относящаяся к конкретной
 * подзадаче или агентской работе… Название должно описывать смысл изменений, а
 * не технический идентификатор агента.»
 *
 * Отсюда устройство: изменения рабочей копии раскладываются на потоки —
 * собственные изменения человека и поток каждого агентского запуска, который
 * трогал этот репозиторий. Так картина изменений становится общей и
 * управляемой, как в GitButler, но без превращения приложения в Git-клиент.
 *
 * Два правила из ТЗ, которые здесь соблюдаются буквально:
 * - ручные изменения человека видны наравне с агентскими и НЕ приписываются
 *   ближайшему агенту (§6.5);
 * - если принадлежность изменения определить нельзя, мы показываем
 *   неопределённость, а не угадываем (§5.4).
 */

import type { CheckoutGitState, SessionGitActivity } from "../../api/types";

/** Откуда взялось изменение: человек, агент или неизвестно. */
export type ChangeOrigin = "user" | "agent" | "unknown";

/**
 * Чьё это изменение по имеющимся данным (§5.4).
 *
 * «Если точное автоматическое распределение невозможно, лучше показывать
 * неопределённость, чем ошибочно приписывать изменение агенту.»
 *
 * Поэтому файл, который агент трогал, но который сейчас изменён в рабочей
 * копии, помечается uncertain: мы не знаем, не правил ли его ещё и человек.
 * Такой файл виден и в потоке агента, и в потоке человека — как пересечение, а
 * не как молчаливое приписывание агенту (§6.5).
 */
export type ChangeAttribution = "user" | "agent" | "uncertain";

/** Файл в потоке изменений. */
export interface ChangeFile {
  /** Путь относительно корня репозитория. */
  path: string;
  /** Что с ним сделано в рабочей копии. */
  status: "modified" | "added" | "deleted" | "conflicted";
  /** Строка, с которой начинается изменение, если известна. */
  line?: number;
  /** Чьё это изменение по имеющимся данным (§5.4). */
  attribution: ChangeAttribution;
}

/** Состояние потока (§5.3). Берётся из фактов, а не из отдельной машины. */
export type ChangeStreamState =
  | "working"
  | "has-changes"
  | "needs-review"
  | "conflicted"
  | "integrated"
  | "rejected";

/** Логический поток изменений (§5.1). */
export interface ChangeStream {
  /** Стабильный ключ потока: по нему запоминается выбор. */
  id: string;
  /** Название, которое человек понимает. */
  title: string;
  origin: ChangeOrigin;
  /** Запуски агентов, чьи изменения собраны в этом потоке. */
  runIds: string[];
  /** Агенты, работавшие над потоком, если известны их имена. */
  agents: string[];
  files: ChangeFile[];
  state: ChangeStreamState;
  /** Файлы, которые правили больше одного потока (§6.3). */
  sharedFiles: string[];
  /** Реальные конфликты git, а не просто общий файл (§6.3). */
  conflicts: string[];
}

/** Файл, который правят несколько потоков — пересечение, но не конфликт. */
export interface ChangeOverlap {
  path: string;
  streams: string[];
}

export interface ChangePicture {
  streams: ChangeStream[];
  /** Пересечения: один файл в нескольких потоках. */
  overlaps: ChangeOverlap[];
  /** Файлы, принадлежность которых определить не удалось (§5.4). */
  unassigned: ChangeFile[];
}

export interface BuildChangePictureInput {
  /** Состояние git рабочей копии. */
  git?: CheckoutGitState;
  /** Git-операции агентов этой сессии. */
  activity?: SessionGitActivity;
  /** Имена агентов по идентификатору запуска, если известны. */
  agentNames?: Record<string, string>;
}

const USER_STREAM_ID = "user";

/** Файлы рабочей копии в виде плоского списка с их состоянием. */
function workingFiles(git: CheckoutGitState | undefined): ChangeFile[] {
  if (git === undefined) return [];
  const out: ChangeFile[] = [];
  const push = (paths: string[], status: ChangeFile["status"]): void => {
    for (const path of paths) {
      if (out.some((file) => file.path === path)) continue;
      out.push({ path, status, attribution: "user" });
    }
  };
  push(git.conflicted ?? [], "conflicted");
  push(git.staged ?? [], "modified");
  push(git.unstaged ?? [], "modified");
  push(git.untracked ?? [], "added");
  return out;
}

/** Файлы, которые по git-событиям трогал конкретный запуск агента. */
function filesByRun(activity: SessionGitActivity | undefined): Map<string, Set<string>> {
  const byRun = new Map<string, Set<string>>();
  for (const event of activity?.events ?? []) {
    if (event.run_id === undefined || event.run_id === "") continue;
    const set = byRun.get(event.run_id) ?? new Set<string>();
    for (const file of event.files ?? []) set.add(file);
    byRun.set(event.run_id, set);
  }
  return byRun;
}

/** Состояние потока по фактам (§5.3): без отдельной машины состояний. */
function stateOf(files: ChangeFile[], hasRun: boolean, conflicted: boolean): ChangeStreamState {
  if (conflicted) return "conflicted";
  if (files.length === 0) return hasRun ? "working" : "integrated";
  return "needs-review";
}

/**
 * Собирает общую картину изменений (§6.1).
 *
 * Порядок потоков: сначала изменения человека, затем агентские — так человек
 * сразу видит, что он сделал сам, и что принесли агенты.
 */
export function buildChangePicture({ git, activity, agentNames = {} }: BuildChangePictureInput): ChangePicture {
  const changed = workingFiles(git);
  const byRun = filesByRun(activity);
  const conflicts = new Set(git?.conflicted ?? []);

  // Что агентские запуски заявили своим: остальное — изменения человека.
  const claimedByAgent = new Map<string, string[]>();
  for (const [runId, files] of byRun) {
    for (const file of files) {
      const runs = claimedByAgent.get(file) ?? [];
      runs.push(runId);
      claimedByAgent.set(file, runs);
    }
  }

  const streams: ChangeStream[] = [];

  // Поток человека (§6.5): изменения, которых не касался ни один агент, плюс
  // те, что агент трогал, но которые сейчас изменены в рабочей копии. Последние
  // помечены uncertain — доказать, что их правил только агент, мы не можем, и
  // молча приписать их агенту было бы враньём (§5.4).
  const userFiles: ChangeFile[] = changed.map((file) => ({
    ...file,
    attribution: claimedByAgent.has(file.path) ? "uncertain" : "user",
  }));
  const userConflicts = userFiles.filter((file) => file.status === "conflicted").map((file) => file.path);
  streams.push({
    id: USER_STREAM_ID,
    title: "Мои изменения",
    origin: "user",
    runIds: [],
    agents: [],
    files: userFiles,
    state: stateOf(userFiles, false, userConflicts.length > 0),
    sharedFiles: [],
    conflicts: userConflicts,
  });

  // Потоки агентов: по одному на запуск, который что-то менял.
  for (const [runId, files] of byRun) {
    const present: ChangeFile[] = changed
      .filter((file) => files.has(file.path))
      .map((file) => ({ ...file, attribution: "agent" }));
    const agent = agentNames[runId];
    const runConflicts = present.filter((file) => file.status === "conflicted").map((file) => file.path);
    streams.push({
      id: `run:${runId}`,
      // Название описывает смысл работы, а не идентификатор запуска (§5.1).
      title: agent === undefined || agent === "" ? "Работа агента" : agent,
      origin: "agent",
      runIds: [runId],
      agents: agent === undefined || agent === "" ? [] : [agent],
      files: present,
      state: stateOf(present, true, runConflicts.length > 0),
      sharedFiles: [],
      conflicts: runConflicts,
    });
  }

  // Пересечения: один файл правят несколько потоков. Это НЕ конфликт, пока
  // git не сказал обратного (§6.3).
  const byFile = new Map<string, string[]>();
  for (const stream of streams) {
    for (const file of stream.files) {
      const owners = byFile.get(file.path) ?? [];
      owners.push(stream.id);
      byFile.set(file.path, owners);
    }
  }
  const overlaps: ChangeOverlap[] = [];
  for (const [path, owners] of byFile) {
    if (owners.length < 2) continue;
    overlaps.push({ path, streams: owners });
    for (const stream of streams) {
      if (owners.includes(stream.id)) stream.sharedFiles.push(path);
    }
  }

  // Изменения, которые агент заявил своим, но которых в рабочей копии уже нет,
  // в картину не попадают: показывать нечего.
  const unassigned = changed.filter((file) => {
    const owners = byFile.get(file.path);
    return owners === undefined || owners.length === 0;
  });

  return {
    streams,
    overlaps,
    unassigned: unassigned.map((file) => ({ ...file, status: conflicts.has(file.path) ? "conflicted" : file.status })),
  };
}

/** Поток, в который попадёт файл, если выбрать «мои изменения» по умолчанию. */
export function userStream(picture: ChangePicture): ChangeStream | undefined {
  return picture.streams.find((stream) => stream.origin === "user");
}

/** Сколько всего файлов в картине — для заголовка, без технических счётчиков. */
export function totalFiles(picture: ChangePicture): number {
  const paths = new Set<string>();
  for (const stream of picture.streams) for (const file of stream.files) paths.add(file.path);
  return paths.size;
}
