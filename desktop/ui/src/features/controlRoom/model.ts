/**
 * Модель Control Room (docs/execution-control-plane.md §8): сортировка §8.4,
 * группировка §8.3 и уровни внимания §8.6. Чистые функции — UI только рисует.
 *
 * Принцип §8.6: `unknown` — это НЕ «норма», а «недостаточно наблюдения»;
 * раны с потерей наблюдаемости поднимаются в списке, чтобы их проверили.
 */

import type { BadgeTone } from "../../design";
import type { MessageKey } from "../../i18n";
import type { EcpAttentionCounts, EcpAttentionLevel, EcpRunRow } from "../../api/ecpTypes";

/** Ярлыки статусов Run (§8.2) — общие для Control Room и Live View. */
export const STATUS_KEYS: Record<string, MessageKey> = {
  running: "ecp.status.running",
  completed: "ecp.status.completed",
  failed: "ecp.status.failed",
  cancelled: "ecp.status.cancelled",
};

/** Ярлыки уровней внимания (§8.6) — «unknown» ≠ «норма». */
export const ATTENTION_KEYS: Record<EcpAttentionLevel, MessageKey> = {
  normal: "ecp.attention.normal",
  attention: "ecp.attention.attention",
  critical: "ecp.attention.critical",
  unknown: "ecp.attention.unknown",
};

/** Режимы группировки (§8.3). По умолчанию — список активных Run («run»). */
export type ControlRoomGroupBy = "run" | "target" | "project" | "workspace" | "status" | "attention";

export const GROUP_BY_MODES: readonly ControlRoomGroupBy[] = [
  "run",
  "target",
  "project",
  "workspace",
  "status",
  "attention",
];

/** Ступени сортировки §8.4: требует внимания → … → недавно завершено. */
export const SortRank = {
  /** Требует немедленного внимания (critical). */
  Immediate: 0,
  /** Потеряно наблюдение (unknown) — проверить, не «норма» (§8.6). */
  ObservabilityLost: 1,
  /** Есть предупреждения (attention / open_alerts). */
  Warnings: 2,
  /** Ожидает пользователя (needs_human). */
  WaitingHuman: 3,
  /** Выполняется. */
  Running: 4,
  /** Простаивает (пауза, ожидание, нет активности). */
  Idle: 5,
  /** Недавно завершено. */
  Finished: 6,
} as const;

export type SortRankValue = (typeof SortRank)[keyof typeof SortRank];

/** Порог «простаивает»: без активности дольше — не «выполняется» (§8.4). */
export const IDLE_AFTER_MS = 15 * 60 * 1000;

const TERMINAL_STATUSES = new Set(["completed", "failed", "cancelled"]);

/** Уровень внимания Run (§8.6): неизвестные значения честно → unknown. */
export function attentionLevel(run: EcpRunRow): EcpAttentionLevel {
  switch (run.attention) {
    case "normal":
    case "attention":
    case "critical":
      return run.attention;
    default:
      return "unknown";
  }
}

export function attentionTone(level: EcpAttentionLevel): BadgeTone {
  switch (level) {
    case "critical":
      return "danger";
    case "attention":
      return "warning";
    case "unknown":
      return "neutral";
    default:
      return "success";
  }
}

/** Завершённый Run (§14.1 терминальные статусы). */
export function isTerminal(run: EcpRunRow): boolean {
  return TERMINAL_STATUSES.has(run.status);
}

/** Длительность Run: started → completed | сейчас. null — начало неизвестно. */
export function runDurationMs(run: EcpRunRow, nowMs: number): number | null {
  const started = Date.parse(run.started_at ?? "");
  if (Number.isNaN(started)) return null;
  const finished = Date.parse(run.completed_at ?? "");
  return (Number.isNaN(finished) ? nowMs : finished) - started;
}

/** Без недавней активности: «простаивает», а не «выполняется» (§8.4). */
export function isStale(run: EcpRunRow, nowMs: number, idleAfterMs = IDLE_AFTER_MS): boolean {
  const at = Date.parse(run.last_activity_at ?? run.started_at ?? "");
  if (Number.isNaN(at)) return !isTerminal(run);
  return nowMs - at > idleAfterMs;
}

/**
 * Ступень сортировки §8.4. Порядок: требует немедленного внимания →
 * потеря наблюдения → предупреждения → ожидает пользователя → выполняется →
 * простаивает → недавно завершено. Не только по времени создания.
 */
export function runSortRank(
  run: EcpRunRow,
  nowMs: number,
  idleAfterMs = IDLE_AFTER_MS,
): SortRankValue {
  const level = attentionLevel(run);
  if (level === "critical") return SortRank.Immediate;
  if (level === "unknown") return SortRank.ObservabilityLost;
  if (level === "attention" || (run.open_alerts ?? 0) > 0) return SortRank.Warnings;
  if (run.needs_human === true) return SortRank.WaitingHuman;
  if (isTerminal(run)) return SortRank.Finished;
  const idle =
    run.control_state === "paused" ||
    run.status === "stalled" ||
    run.status === "waiting" ||
    isStale(run, nowMs, idleAfterMs);
  return idle ? SortRank.Idle : SortRank.Running;
}

function activityTime(run: EcpRunRow): number {
  // Завершённые сортируются по завершению (§8.4 «недавно завершено»),
  // активные — по последней активности.
  const source = isTerminal(run)
    ? (run.completed_at ?? run.last_activity_at ?? run.started_at ?? "")
    : (run.last_activity_at ?? run.completed_at ?? run.started_at ?? "");
  const at = Date.parse(source);
  return Number.isNaN(at) ? 0 : at;
}

/** Сортировка §8.4: ступень, затем недавность активности (завершённые — по завершению). */
export function sortRuns(
  runs: readonly EcpRunRow[],
  nowMs: number = Date.now(),
  idleAfterMs = IDLE_AFTER_MS,
): EcpRunRow[] {
  return [...runs].sort((a, b) => {
    const byRank = runSortRank(a, nowMs, idleAfterMs) - runSortRank(b, nowMs, idleAfterMs);
    if (byRank !== 0) return byRank;
    return activityTime(b) - activityTime(a);
  });
}

/** Группа строк Control Room (§8.3). */
export interface RunGroup {
  /** Ключ группы (id Target/проекта/…, статус, уровень внимания; «all» — без группировки). */
  key: string;
  /** Сырой ярлык (имя проекта, id Target) — если нет ключа локализации. */
  label?: string;
  runs: EcpRunRow[];
}

function groupLabel(run: EcpRunRow, mode: ControlRoomGroupBy): { key: string; label?: string } {
  switch (mode) {
    case "target":
      return { key: run.correlation?.target_id ?? "", label: run.correlation?.target_id ?? "" };
    case "project":
      return { key: run.project ?? "", label: run.project ?? "" };
    case "workspace":
      return { key: run.correlation?.workspace_id ?? "", label: run.correlation?.workspace_id ?? "" };
    case "status":
      return { key: run.status };
    case "attention":
      return { key: attentionLevel(run) };
    case "run":
    default:
      return { key: "all" };
  }
}

/**
 * Группировка §8.3: Run / Target / проект / Workspace / статус / внимание.
 * Пустые привязки собираются в честную группу «без привязки» (key: "").
 * Группы упорядочены по самому срочному рану внутри.
 */
export function groupRuns(
  runs: readonly EcpRunRow[],
  mode: ControlRoomGroupBy,
  nowMs: number = Date.now(),
): RunGroup[] {
  const sorted = sortRuns(runs, nowMs);
  const byKey = new Map<string, RunGroup>();
  for (const run of sorted) {
    const { key, label } = groupLabel(run, mode);
    const group = byKey.get(key) ?? { key, label, runs: [] };
    group.runs.push(run);
    byKey.set(key, group);
  }
  return [...byKey.values()];
}

/** Счётчики уровней внимания (§8.6): сервер — источник истины, локально — сводка. */
export function computeAttentionCounts(runs: readonly EcpRunRow[]): EcpAttentionCounts {
  const counts: EcpAttentionCounts = { normal: 0, attention: 0, critical: 0, unknown: 0 };
  for (const run of runs) {
    counts[attentionLevel(run)] += 1;
  }
  return counts;
}

/** Доступные быстрые действия Run (§8.5): терминальные не управляются. */
export function runQuickActions(run: EcpRunRow): {
  pause: boolean;
  resume: boolean;
  stop: boolean;
} {
  const terminal = isTerminal(run);
  const paused = run.control_state === "paused";
  return {
    pause: !terminal && !paused,
    resume: !terminal && paused,
    stop: !terminal,
  };
}

/** Длительность в человекочитаемом виде («2h 5m», «45s»). */
export function formatDuration(ms: number): string {
  const totalSeconds = Math.max(0, Math.round(ms / 1000));
  const hours = Math.floor(totalSeconds / 3600);
  const minutes = Math.floor((totalSeconds % 3600) / 60);
  const seconds = totalSeconds % 60;
  if (hours > 0) return `${hours}h ${minutes}m`;
  if (minutes > 0) return `${minutes}m ${seconds}s`;
  return `${seconds}s`;
}

/** Короткий id («r-34abcd12») для плотных строк. */
export function shortId(value: string | undefined, tail = 8): string {
  if (value === undefined || value === "") return "—";
  return value.length <= tail + 2 ? value : `${value.slice(0, 2)}-${value.slice(-tail)}`;
}
