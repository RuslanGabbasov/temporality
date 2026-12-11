/**
 * Локальное исполнение (§5.2 плана UX): вызовы на машине пользователя
 * распознаются по имени тула из журнала ядра — они выделяются в ленте
 * чата/трейса и уведомлением на десктопе.
 */

import { describe, expect, it } from "vitest";

import { isLocalExecutionTool, LOCAL_EXECUTION_TOOLS } from "./streamEvents";

describe("isLocalExecutionTool", () => {
  it("локальные тулы §5.2 распознаются, прочие — нет", () => {
    for (const tool of LOCAL_EXECUTION_TOOLS) {
      expect(isLocalExecutionTool(tool)).toBe(true);
    }
    expect(isLocalExecutionTool("run_command")).toBe(false);
    expect(isLocalExecutionTool("read_file")).toBe(false);
    expect(isLocalExecutionTool("mcp__server__tool")).toBe(false);
    expect(isLocalExecutionTool("")).toBe(false);
    expect(isLocalExecutionTool(undefined)).toBe(false);
    expect(isLocalExecutionTool(42)).toBe(false);
  });
});
