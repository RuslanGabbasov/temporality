// @vitest-environment jsdom
/**
 * Панель артефактов — сворачивание списка кнопкой-заголовком внутри блока
 * (эталон — шеврон «Содержания»): свёрнутый список сжимается до шеврона,
 * сетка отдаёт ширину документу; пункты и заголовок исчезают и возвращаются.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { Artifact } from "../../api/types";

// React 19 требует явной отметки тестового окружения для act(...).
;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

vi.mock("./api", () => ({
  loadAnnotations: vi.fn(async () => []),
  addAnnotation: vi.fn(),
  deleteAnnotation: vi.fn(async () => {}),
  downloadArtifact: vi.fn(async () => ""),
  // Чистая резолюция тела версии — как в api.ts (встроенный контент версии
  // или тела текущей версии).
  versionContent: (artifact: Artifact, versionId: string): string => {
    const version = (artifact.versions ?? []).find((v) => v.id === versionId);
    if (version?.content !== undefined) return version.content;
    if (versionId === artifact.current_version && artifact.content !== undefined) return artifact.content;
    return "";
  },
}));

import { ArtifactsPanel } from "./ArtifactsPanel";

const DOC = ["# Заголовок", "", "Первый абзац с текстом.", "", "## Раздел", "", "Текст раздела."].join("\n");

function makeArtifact(): Artifact {
  return {
    id: "art-1",
    kind: "document",
    title: "Документ",
    mime_type: "text/markdown",
    created_at: "2026-12-09T10:00:00Z",
    current_version: "v1",
    versions: [{ id: "v1", version: 1, created_at: "2026-12-09T10:00:00Z", content: DOC }],
    review_state: "pending",
    content: DOC,
  };
}

let root: Root;
let container: HTMLElement;

function renderPanel() {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  return act(async () => {
    root.render(
      <ArtifactsPanel
        artifacts={[makeArtifact()]}
        selectedId="art-1"
        onSelect={vi.fn()}
        onReview={vi.fn()}
        onEdit={vi.fn(async () => true)}
      />,
    );
  });
}

afterEach(() => {
  act(() => root?.unmount());
  container?.remove();
});

describe("ArtifactsPanel", () => {
  it("сворачивает список кнопкой-заголовком внутри блока списка", async () => {
    await renderPanel();

    const panel = container.querySelector(".artifacts-panel") as HTMLElement;
    const aside = container.querySelector(".artifact-list") as HTMLElement;
    const toggle = aside.querySelector(".artifact-list__toggle") as HTMLButtonElement;
    // Кнопка — внутри блока списка, с заголовком и пунктом.
    expect(toggle).toBeTruthy();
    expect(toggle.querySelector(".artifact-list__title")?.textContent).not.toBe("");
    expect(aside.querySelectorAll(".thread-item").length).toBe(1);

    // Свёрнуто: список сжимается до шеврона, документ забирает ширину.
    await act(async () => {
      toggle.click();
    });
    expect(panel.classList.contains("artifacts-panel--list-collapsed")).toBe(true);
    expect(aside.classList.contains("artifact-list--collapsed")).toBe(true);
    expect(toggle.querySelector(".artifact-list__title")).toBeNull();
    expect(aside.querySelectorAll(".thread-item").length).toBe(0);

    // Разворачивание возвращает заголовок и пункты.
    await act(async () => {
      toggle.click();
    });
    expect(panel.classList.contains("artifacts-panel--list-collapsed")).toBe(false);
    expect(aside.classList.contains("artifact-list--collapsed")).toBe(false);
    expect(toggle.querySelector(".artifact-list__title")?.textContent).not.toBe("");
    expect(aside.querySelectorAll(".thread-item").length).toBe(1);
  });
});
