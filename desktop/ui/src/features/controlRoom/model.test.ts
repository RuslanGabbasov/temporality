/**
 * Юнит-тесты модели Control Room (§8): сортировка §8.4 (требует внимания →
 * предупреждения → ожидает пользователя → выполняется → простаивает →
 * недавно завершено), группировка §8.3 и уровни внимания §8.6 (unknown —
 * честное «недостаточно наблюдения», не «норма»).
 */

import { describe, expect, it } from "vitest";

import type { EcpRunRow } from "../../api/ecpTypes";
import {
  SortRank,
  attentionLevel,
  computeAttentionCounts,
  formatDuration,
  groupRuns,
  isTerminal,
  runQuickActions,
  runSortRank,
  shortId,
  sortRuns,
} from "./model";

const NOW = Date.parse("2026-12-16T12:00:00Z");

function run(overrides: Partial<EcpRunRow> = {}): EcpRunRow {
  return {
    run_id: "run-1",
    title: "Задача",
    status: "running",
    control_state: "",
    started_at: "2026-12-16T11:00:00Z",
    last_activity_at: "2026-12-16T11:59:00Z",
    attention: "normal",
    attention_reasons: [],
    open_alerts: 0,
    open_interventions: 0,
    needs_human: false,
    ...overrides,
  };
}

describe("уровни внимания (§8.6)", () => {
  it("неизвестное значение внимания — честно unknown", () => {
    expect(attentionLevel(run({ attention: "" }))).toBe("unknown");
    expect(attentionLevel(run({ attention: "что-то новое" }))).toBe("unknown");
    expect(attentionLevel(run({ attention: "critical" }))).toBe("critical");
  });

  it("unknown не считается нормой", () => {
    const counts = computeAttentionCounts([
      run({ run_id: "a", attention: "normal" }),
      run({ run_id: "b", attention: "unknown" }),
      run({ run_id: "c", attention: "unknown" }),
      run({ run_id: "d", attention: "critical" }),
    ]);
    expect(counts).toEqual({ normal: 1, attention: 0, critical: 1, unknown: 2 });
  });
});

describe("сортировка §8.4", () => {
  it("порядок ступеней: немедленное → потеря наблюдения → предупреждения → ожидает → выполняется → простаивает → завершено", () => {
    const rows = [
      run({ run_id: "finished", status: "completed", attention: "normal", completed_at: "2026-12-16T11:30:00Z" }),
      run({ run_id: "idle", control_state: "paused" }),
      run({ run_id: "running" }),
      run({ run_id: "waiting", needs_human: true }),
      run({ run_id: "warnings", open_alerts: 2 }),
      run({ run_id: "lost", attention: "unknown" }),
      run({ run_id: "critical", attention: "critical" }),
    ];
    expect(sortRuns(rows, NOW).map((row) => row.run_id)).toEqual([
      "critical",
      "lost",
      "warnings",
      "waiting",
      "running",
      "idle",
      "finished",
    ]);
  });

  it("attention без алертов тоже попадает в ступень предупреждений", () => {
    expect(runSortRank(run({ attention: "attention" }), NOW)).toBe(SortRank.Warnings);
    expect(runSortRank(run({ open_alerts: 1 }), NOW)).toBe(SortRank.Warnings);
    expect(runSortRank(run({ needs_human: true }), NOW)).toBe(SortRank.WaitingHuman);
  });

  it("давно без активности — «простаивает», недавно — «выполняется»", () => {
    const stale = run({ run_id: "stale", last_activity_at: "2026-12-16T10:00:00Z" });
    const fresh = run({ run_id: "fresh", last_activity_at: "2026-12-16T11:59:00Z" });
    expect(runSortRank(stale, NOW)).toBe(SortRank.Idle);
    expect(runSortRank(fresh, NOW)).toBe(SortRank.Running);
  });

  it("внутри ступени — по недавности активности, а не по порядку создания", () => {
    const older = run({ run_id: "older", last_activity_at: "2026-12-16T11:00:00Z" });
    const newer = run({ run_id: "newer", last_activity_at: "2026-12-16T11:58:00Z" });
    expect(sortRuns([older, newer], NOW).map((row) => row.run_id)).toEqual(["newer", "older"]);
  });

  it("недавно завершённые — в конце, последние завершения первыми", () => {
    const done1 = run({ run_id: "done1", status: "completed", completed_at: "2026-12-16T09:00:00Z" });
    const done2 = run({ run_id: "done2", status: "failed", completed_at: "2026-12-16T11:00:00Z" });
    expect(sortRuns([done1, done2], NOW).map((row) => row.run_id)).toEqual(["done2", "done1"]);
    expect(isTerminal(done2)).toBe(true);
    expect(isTerminal(run())).toBe(false);
  });
});

describe("группировка §8.3", () => {
  const rows = [
    run({ run_id: "r1", project: "alpha", correlation: { target_id: "ws-n1", workspace_id: "exws-1" }, status: "running" }),
    run({ run_id: "r2", project: "beta", correlation: { target_id: "ws-n1", workspace_id: "exws-2" }, status: "running" }),
    run({ run_id: "r3", project: "alpha", status: "completed", completed_at: "2026-12-16T10:00:00Z" }),
    run({ run_id: "r4", status: "failed", attention: "critical", completed_at: "2026-12-16T11:00:00Z" }),
  ];

  it("по умолчанию (run) — плоский список активных Run", () => {
    const groups = groupRuns(rows, "run", NOW);
    expect(groups).toHaveLength(1);
    expect(groups[0].key).toBe("all");
    expect(groups[0].runs.map((row) => row.run_id)).toEqual(["r4", "r1", "r2", "r3"]);
  });

  it("по Target: привязки группируются, строки без привязки — честная группа", () => {
    const groups = groupRuns(rows, "target", NOW);
    expect(groups.map((group) => group.key).sort()).toEqual(["", "ws-n1"]);
    const linked = groups.find((group) => group.key === "ws-n1");
    expect(linked?.runs.map((row) => row.run_id)).toEqual(["r1", "r2"]);
  });

  it("по проекту, статусу и вниманию", () => {
    expect(groupRuns(rows, "project", NOW).map((group) => group.key).sort()).toEqual(["", "alpha", "beta"]);
    expect(groupRuns(rows, "status", NOW).map((group) => group.key).sort()).toEqual([
      "completed",
      "failed",
      "running",
    ]);
    expect(groupRuns(rows, "attention", NOW).map((group) => group.key).sort()).toEqual([
      "critical",
      "normal",
    ]);
  });
});

describe("быстрые действия (§8.5)", () => {
  it("терминальный Run не управляется, пауза переключает resume", () => {
    expect(runQuickActions(run({ status: "cancelled" }))).toEqual({ pause: false, resume: false, stop: false });
    expect(runQuickActions(run())).toEqual({ pause: true, resume: false, stop: true });
    expect(runQuickActions(run({ control_state: "paused" }))).toEqual({ pause: false, resume: true, stop: true });
  });
});

describe("форматирование", () => {
  it("длительность и короткий id", () => {
    expect(formatDuration(45_000)).toBe("45s");
    expect(formatDuration(5 * 60_000 + 30_000)).toBe("5m 30s");
    expect(formatDuration(2 * 3_600_000 + 5 * 60_000)).toBe("2h 5m");
    expect(shortId("")).toBe("—");
    expect(shortId(undefined)).toBe("—");
    expect(shortId("run-1234567890")).toBe("ru-34567890");
    expect(shortId("run-1")).toBe("run-1");
  });
});
