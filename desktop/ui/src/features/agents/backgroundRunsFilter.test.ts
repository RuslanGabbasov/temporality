/** Навигация по Background Runs (N-05): поиск и фильтры статусов. */

import { describe, expect, it } from "vitest";

import type { AgentRun } from "../../api/types";
import { filterRuns } from "./BackgroundRunsPanel";

const run = (over: Partial<AgentRun>): AgentRun => ({
  run_id: "run-1",
  title: "Отчёт по продажам",
  status: "running",
  project: "proj",
  ...over,
});

describe("filterRuns (N-05)", () => {
  const runs: AgentRun[] = [
    run({ run_id: "run-1", title: "Отчёт по продажам", status: "running" }),
    run({ run_id: "run-2", title: "Deploy staging", status: "completed", project: "infra" }),
    run({ run_id: "run-3", title: "Сбор метрик", status: "failed" }),
    run({ run_id: "run-4", title: "Cleanup", status: "cancelled", task_id: "task-77" }),
  ];

  it("ищет по заголовку, id, проекту и задаче", () => {
    expect(filterRuns(runs, "продаж", "all").map((r) => r.run_id)).toEqual(["run-1"]);
    expect(filterRuns(runs, "run-2", "all").map((r) => r.run_id)).toEqual(["run-2"]);
    expect(filterRuns(runs, "infra", "all").map((r) => r.run_id)).toEqual(["run-2"]);
    expect(filterRuns(runs, "task-77", "all").map((r) => r.run_id)).toEqual(["run-4"]);
  });

  it("фильтрует по статусу", () => {
    expect(filterRuns(runs, "", "running").map((r) => r.run_id)).toEqual(["run-1"]);
    expect(filterRuns(runs, "", "done").map((r) => r.run_id)).toEqual(["run-2"]);
    expect(filterRuns(runs, "", "failed").map((r) => r.run_id)).toEqual(["run-3", "run-4"]);
  });

  it("пустой результат — честно пусто", () => {
    expect(filterRuns(runs, "нет такого", "all")).toEqual([]);
  });
});
