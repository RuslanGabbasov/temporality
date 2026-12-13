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
  // Номер показанной версии — как в api.ts: из строки версий, иначе из
  // current_version ("v3" → 3); пустой список версий не отключает замечания.
  displayedVersion: (artifact: Artifact, versionId: string): number | undefined => {
    const version = (artifact.versions ?? []).find((v) => v.id === versionId);
    if (version !== undefined) return version.version;
    if (versionId === artifact.current_version) {
      const parsed = /^v(\d+)$/.exec(versionId);
      return parsed === null ? undefined : Number(parsed[1]);
    }
    return undefined;
  },
}));

import { ArtifactsPanel } from "./ArtifactsPanel";

const DOC = ["# Заголовок", "", "Первый абзац с текстом.", "", "## Раздел", "", "Текст раздела."].join("\n");

function makeArtifact(overrides: Partial<Artifact> = {}): Artifact {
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
    ...overrides,
  };
}

let root: Root;
let container: HTMLElement;

function renderPanel(items: Artifact[] = [makeArtifact()]) {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  return act(async () => {
    root.render(
      <ArtifactsPanel
        artifacts={items}
        selectedId={items[0]?.id}
        onSelect={vi.fn()}
        onReview={vi.fn()}
        onEdit={vi.fn(async () => true)}
      />,
    );
  });
}

// Ввод в контролируемый input: React перехватывает сеттер value,
// поэтому значение ставится нативным сеттером прототипа.
function typeQuery(value: string) {
  const input = container.querySelector(".artifact-list__search input") as HTMLInputElement;
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
  return act(async () => {
    setter?.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

// Дебаунс поиска — 300 мс; ждём с запасом.
function settle() {
  return act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 350));
  });
}

function rowCount(): number {
  return container.querySelectorAll(".artifact-list .thread-item").length;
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

  it("поиск фильтрует список по названию, id и описанию — с дебаунсом", async () => {
    await renderPanel([
      makeArtifact(),
      makeArtifact({ id: "art-2", title: "Отчёт по продажам", description: "Выручка за квартал" }),
      makeArtifact({ id: "spec-3", title: "План работ", description: "Маршрут релиза" }),
    ]);
    expect(rowCount()).toBe(3);

    // До срабатывания дебаунса список не фильтруется.
    await typeQuery("отч");
    expect(rowCount()).toBe(3);
    await settle();
    expect(rowCount()).toBe(1);
    expect(container.querySelector(".thread-item__title")?.textContent).toBe("Отчёт по продажам");

    // По id.
    await typeQuery("spec");
    await settle();
    expect(rowCount()).toBe(1);
    expect(container.querySelector(".thread-item__title")?.textContent).toBe("План работ");

    // По описанию.
    await typeQuery("выручка");
    await settle();
    expect(rowCount()).toBe(1);
    expect(container.querySelector(".thread-item__title")?.textContent).toBe("Отчёт по продажам");
  });

  it("очистка возвращает полный список; пустое состояние — когда ничего не найдено", async () => {
    await renderPanel([
      makeArtifact(),
      makeArtifact({ id: "art-2", title: "Отчёт по продажам" }),
    ]);

    await typeQuery("нет такого");
    await settle();
    expect(rowCount()).toBe(0);
    const empty = container.querySelector(".artifact-list__empty");
    expect(empty).toBeTruthy();
    expect(empty?.textContent?.trim().length ?? 0).toBeGreaterThan(0);

    // Очистка — мгновенно, без ожидания дебаунса; кнопка очистки исчезает.
    const clear = container.querySelector(".artifact-list__clear") as HTMLButtonElement;
    expect(clear).toBeTruthy();
    await act(async () => {
      clear.click();
    });
    expect(rowCount()).toBe(2);
    expect(container.querySelector(".artifact-list__empty")).toBeNull();
    expect(container.querySelector(".artifact-list__clear")).toBeNull();
  });
});
