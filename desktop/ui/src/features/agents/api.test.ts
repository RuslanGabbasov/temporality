/**
 * versionContent: реальное тело версии важнее summary; тело артефакта —
 * для текущей версии, summary — запасной путь для старых данных.
 */

import { describe, expect, it } from "vitest";

import type { Artifact } from "../../api/types";
import { artifactFileName, displayedVersion, versionContent } from "./api";

function artifact(overrides: Partial<Artifact> = {}): Artifact {
  return {
    id: "art-1",
    kind: "document",
    title: "Документ",
    mime_type: "text/markdown",
    created_at: "2026-12-07T10:00:00Z",
    current_version: "v2",
    versions: [
      { id: "v1", version: 1, summary: "сводка первой", created_at: "2026-12-06T10:00:00Z" },
      {
        id: "v2",
        version: 2,
        summary: "сводка второй",
        content: "# Тело второй",
        created_at: "2026-12-07T10:00:00Z",
      },
    ],
    review_state: "pending",
    ...overrides,
  };
}

describe("versionContent", () => {
  it("prefers the version body over the summary", () => {
    expect(versionContent(artifact(), "v2")).toBe("# Тело второй");
  });

  it("falls back to the artifact body for the current version", () => {
    const candidate = artifact({
      content: "# Живое тело",
      versions: [{ id: "v2", version: 2, summary: "сводка", created_at: "2026-12-07T10:00:00Z" }],
    });
    expect(versionContent(candidate, "v2")).toBe("# Живое тело");
  });

  it("falls back to the summary when no body is available", () => {
    expect(versionContent(artifact(), "v1")).toBe("сводка первой");
    expect(versionContent(artifact({ versions: [] }), "v3")).toBe("");
  });
});

describe("displayedVersion", () => {
  it("берёт номер из строки версии", () => {
    expect(displayedVersion(artifact(), "v2")).toBe(2);
    expect(displayedVersion(artifact(), "v1")).toBe(1);
  });

  it("фолбэк на current_version: пустой список строк версий не отключает замечания (регрессия: старый сервер отдавал versions: [] — меню выделения молча не открывалось)", () => {
    expect(displayedVersion(artifact({ versions: [] }), "v2")).toBe(2);
    expect(displayedVersion(artifact({ versions: [], current_version: "v11" }), "v11")).toBe(11);
  });

  it("не выдумывает номер для несовпадающего id или не-v-формата", () => {
    expect(displayedVersion(artifact({ versions: [] }), "v9")).toBeUndefined();
    expect(displayedVersion(artifact(), "nope")).toBeUndefined();
    expect(displayedVersion(artifact({ current_version: "sha:abc" }), "sha:abc")).toBeUndefined();
  });
});

describe("artifactFileName", () => {
  it("добавляет расширение по типу содержимого и сохраняет явное", () => {
    expect(artifactFileName(artifact({ title: "Смета", mime_type: "text/markdown" }))).toBe("Смета.md");
    expect(artifactFileName(artifact({ title: "Лог", mime_type: "text/plain" }))).toBe("Лог.txt");
    expect(artifactFileName(artifact({ title: "Отчёт.md" }))).toBe("Отчёт.md");
    expect(artifactFileName(artifact({ title: "", id: "art-7" }))).toBe("art-7.md");
  });
});
