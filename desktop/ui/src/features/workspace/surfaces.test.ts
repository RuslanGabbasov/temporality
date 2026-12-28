/**
 * Среды исполнения в разговоре (§7.3 ТЗ next-ux-refactoring2): «вот эту задачу
 * выполни в своей песочнице на сервере, а эту иди на стенд такой-то, а если не
 * указано — на моём локальном ноуте».
 */

import { describe, expect, it } from "vitest";

import type { ExecutionTarget } from "../../api/types";
import { baseSurfaces, surfaceMentioned, targetSurfaces } from "./surfaces";

const LABELS = {
  local: "Мой компьютер",
  localHint: "локальная машина",
  sandbox: "Серверная песочница",
  sandboxHint: "на сервере",
};

function target(patch: Partial<ExecutionTarget>): ExecutionTarget {
  return {
    id: patch.id ?? "target-1",
    owner_id: "dev",
    name: patch.name ?? "Стенд 2",
    type: patch.type ?? "server",
    adapter: "ssh",
    trust_level: "standard",
    enabled: patch.enabled ?? true,
    capabilities: [],
    registered_at: "2026-12-01T00:00:00Z",
    connection_state: patch.connection_state ?? "online",
    workspaces_count: 0,
    ...patch,
  } as ExecutionTarget;
}

describe("среды исполнения в чате", () => {
  it("своя машина и серверная песочница предлагаются всегда и идут первыми", () => {
    const list = baseSurfaces(LABELS);
    expect(list.map((item) => item.value)).toEqual(["local", "sandbox"]);
    expect(list[0]!.kind).toBe("local");
    expect(list[1]!.kind).toBe("sandbox");
  });

  it("цели берутся из реестра, отключённые и отозванные не предлагаются", () => {
    const list = targetSurfaces([
      target({ id: "t-1", name: "Стенд 2" }),
      target({ id: "t-2", name: "Выключенный", enabled: false }),
      target({ id: "t-3", name: "Отозванный", revoked_at: "2026-12-02T00:00:00Z" }),
      target({ id: "t-4", name: "Не в сети", connection_state: "offline" }),
    ]);
    expect(list.map((item) => item.label)).toEqual(["Стенд 2", "Не в сети"]);
    // Доступность видна, но не прячет цель: офлайн-стенд человек тоже может назвать.
    expect(list.find((item) => item.label === "Не в сети")?.online).toBe(false);
  });

  it("уже названную среду видно в тексте", () => {
    expect(surfaceMentioned("прогони тесты @env:sandbox")).toBe("sandbox");
    expect(surfaceMentioned("задеплой @env:stand-2 вчера")).toBe("stand-2");
    expect(surfaceMentioned("обычная просьба")).toBeUndefined();
  });
});
