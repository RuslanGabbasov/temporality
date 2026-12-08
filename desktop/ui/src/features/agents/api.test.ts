/**
 * versionContent: реальное тело версии важнее summary; тело артефакта —
 * для текущей версии, summary — запасной путь для старых данных.
 */

import { describe, expect, it } from "vitest";

import type { Artifact } from "../../api/types";
import { artifactFileName, versionContent } from "./api";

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

describe("artifactFileName", () => {
  it("добавляет расширение по типу содержимого и сохраняет явное", () => {
    expect(artifactFileName(artifact({ title: "Смета", mime_type: "text/markdown" }))).toBe("Смета.md");
    expect(artifactFileName(artifact({ title: "Лог", mime_type: "text/plain" }))).toBe("Лог.txt");
    expect(artifactFileName(artifact({ title: "Отчёт.md" }))).toBe("Отчёт.md");
    expect(artifactFileName(artifact({ title: "", id: "art-7" }))).toBe("art-7.md");
  });
});
