import { describe, expect, it } from "vitest";

import {
  ExtensionScriptError,
  evaluateExtensionConfig,
  evaluateProgram,
  validateProgram,
  type ExtensionWidgetConfig,
} from "./extensionEngine";

const tasks = [
  { title: "A", status: "completed", estimate: 30 },
  { title: "B", status: "planned", estimate: 10 },
  { title: "C", status: "planned", estimate: 20 },
];

describe("evaluateProgram", () => {
  it("evaluates expressions with precedence", () => {
    expect(evaluateProgram("1 + 2 * 3", {})).toBe(7);
    expect(evaluateProgram("(1 + 2) * 3", {})).toBe(9);
    expect(evaluateProgram("2 > 1 && 1 == 1", {})).toBe(true);
    expect(evaluateProgram("!false", {})).toBe(true);
  });

  it("evaluates conditions", () => {
    const input = { load: 8 };
    expect(evaluateProgram("load > 5 ? 'busy' : 'calm'", input)).toBe("busy");
    expect(evaluateProgram("if(load > 5, 'busy', 'calm')", input)).toBe("busy");
  });

  it("evaluates aggregations and filters", () => {
    const input = { tasks };
    expect(evaluateProgram("count(tasks)", input)).toBe(3);
    expect(evaluateProgram("count(where(tasks, 'status', '==', 'planned'))", input)).toBe(2);
    expect(evaluateProgram("sum(where(tasks, 'status', '==', 'planned'), 'estimate')", input)).toBe(30);
    expect(evaluateProgram("avg(tasks, 'estimate')", input)).toBe(20);
    expect(evaluateProgram("max(tasks, 'estimate')", input)).toBe(30);
    expect(evaluateProgram("first(where(tasks, 'estimate', '>=', 20)).title", input)).toBe("A");
  });

  it("builds computed state from an ordered expression map", () => {
    const source = `{
      "planned": count(where(tasks, 'status', '==', 'planned')),
      "label": planned > 1 ? 'busy' : 'ok',
      "total_estimate": sum(tasks, 'estimate')
    }`;
    expect(evaluateProgram(source, { tasks })).toEqual({
      planned: 2,
      label: "busy",
      total_estimate: 60,
    });
  });

  it("supports nested field access and indexing", () => {
    const input = { user: { profile: { name: "Ada" } }, list: [10, 20] };
    expect(evaluateProgram("user.profile.name", input)).toBe("Ada");
    expect(evaluateProgram("list[1]", input)).toBe(20);
    expect(evaluateProgram("coalesce(user.missing, 'fallback')", input)).toBe("fallback");
  });

  it("rejects unknown identifiers and functions", () => {
    expect(() => evaluateProgram("missing + 1", {})).toThrow(ExtensionScriptError);
    expect(() => evaluateProgram("os_exec('ls')", {})).toThrow(/unknown function/);
    expect(() => evaluateProgram("http_get('https://example.com')", {})).toThrow(/unknown function/);
    expect(() => evaluateProgram("fs_read('/etc/passwd')", {})).toThrow(/unknown function/);
  });

  it("is deterministic for the same input", () => {
    const source = `{"score": sum(tasks, 'estimate') / count(tasks)}`;
    const first = evaluateProgram(source, { tasks });
    const second = evaluateProgram(source, { tasks });
    expect(first).toEqual(second);
    expect(first).toEqual({ score: 20 });
  });
});

describe("extension widgets", () => {
  it("renders config into computed state", () => {
    const config: ExtensionWidgetConfig = {
      manifest: {
        id: "widgets.pulse",
        version: "1.0.0",
        description: "Pulse",
        requested_permissions: ["metrics:compute"],
        resource_limits: { max_memory_bytes: 65536, max_cpu_time_ms: 50 },
        enabled: true,
      },
      engine: "expr",
      script: `{"open": count(where(tasks, 'status', '!=', 'completed')), "load": sum(tasks, 'estimate')}`,
    };
    expect(evaluateExtensionConfig(config, { tasks })).toEqual({ open: 2, load: 60 });
  });
});

describe("validateProgram", () => {
  it("checks syntax without executing", () => {
    expect(() => validateProgram("1 + 1")).not.toThrow();
    expect(() => validateProgram(`{"a": 1 + 1, "b": a * 2}`)).not.toThrow();
    expect(() => validateProgram("1 +")).toThrow(ExtensionScriptError);
    expect(() => validateProgram(`{"a": 1 +}`)).toThrow(ExtensionScriptError);
  });
});
