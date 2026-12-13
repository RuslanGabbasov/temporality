// @vitest-environment jsdom
/**
 * Документ артефакта — единый рендер (@temporality/ui-core, паритет с
 * веб-эталоном): outline-дерево с веб-семантикой сворачивания, метки
 * замечаний поверх тела и попап активного замечания по клику на метку.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { Artifact, ArtifactAnnotation } from "../../api/types";

const note: ArtifactAnnotation = {
  id: "ann-1",
  version: 1,
  kind: "change",
  quote: "Первый",
  // Офсеты отрендеренного тела: «Заголовок» + '\n' (реакт-markdown оставляет
  // текстовый узел разделителя) + «Первый…».
  start_offset: 10,
  end_offset: 16,
  replacement: "Новый",
  comment: "уточнить",
  created_by: "reviewer",
  created_at: "2026-12-07T10:00:00Z",
};

// React 19 требует явной отметки тестового окружения для act(...).
;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

vi.mock("./api", () => ({
  loadAnnotations: vi.fn(async () => [note]),
  addAnnotation: vi.fn(),
  deleteAnnotation: vi.fn(async () => {}),
}));

import { ArtifactDocument } from "./ArtifactDocument";

const DOC = ["# Заголовок", "", "Первый абзац с текстом.", "", "## Раздел", "", "Текст раздела."].join("\n");

function makeArtifact(): Artifact {
  return {
    id: "art-1",
    kind: "document",
    title: "Документ",
    mime_type: "text/markdown",
    created_at: "2026-12-07T10:00:00Z",
    current_version: "v1",
    versions: [{ id: "v1", version: 1, created_at: "2026-12-07T10:00:00Z" }],
    review_state: "pending",
    content: DOC,
  };
}

let root: Root;
let container: HTMLElement;

async function mount() {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  await act(async () => {
    root.render(<ArtifactDocument artifact={makeArtifact()} content={DOC} version={1} />);
  });
  // Метки замечаний переносятся после рендера тела (проходы 60/700ms).
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 800));
  });
}

afterEach(() => {
  act(() => root?.unmount());
  container?.remove();
});

describe("ArtifactDocument", () => {
  it("рендерит outline-дерево с веб-семантикой сворачивания", async () => {
    await mount();
    const items = [...container.querySelectorAll(".artifact-outline-item")];
    expect(items.map((el) => el.textContent)).toEqual(["Заголовок", "Раздел"]);
    // Свёртывание по заголовку — пункты исчезают, разворачивание возвращает.
    const title = container.querySelector(".artifact-outline-title") as HTMLButtonElement;
    await act(async () => {
      title.click();
    });
    expect(container.querySelectorAll(".artifact-outline-item").length).toBe(0);
    expect(container.querySelector(".artifact-outline")?.classList.contains("collapsed")).toBe(true);
    await act(async () => {
      title.click();
    });
    expect(container.querySelectorAll(".artifact-outline-item").length).toBe(2);
  });

  it("подсвечивает фрагменты замечаний и открывает попап по клику на метку", async () => {
    await mount();
    const mark = container.querySelector("mark.artifact-ann") as HTMLElement;
    expect(mark).toBeTruthy();
    expect(mark.textContent).toBe("Первый");
    expect(mark.dataset.annId).toBe("ann-1");
    expect(mark.dataset.kind).toBe("change");
    // Список замечаний (рейл) — с цитатой и заменой.
    const rail = container.querySelector(".artifact-review-rail");
    expect(rail?.textContent).toContain("Первый");
    expect(rail?.textContent).toContain("→ Новый");
    // Клик по метке — попап с содержанием замечания у фрагмента.
    expect(container.querySelector(".artifact-note-popover")).toBeNull();
    await act(async () => {
      mark.click();
    });
    const popover = container.querySelector(".artifact-note-popover");
    expect(popover).toBeTruthy();
    expect(popover?.querySelector(".artifact-note-popover-quote")?.textContent).toBe("Первый");
    expect(popover?.textContent).toContain("→ Новый");
    expect(popover?.textContent).toContain("уточнить");
  });

  it("создание по выделению: черновик переживает свёртывание выделения при фокусе в поле", async () => {
    await mount();

    // Абзац без замечаний — стабильные текстовые узлы после репейнтов меток.
    const para = [...container.querySelectorAll("p")].find((el) => el.textContent === "Текст раздела.");
    expect(para).toBeTruthy();
    const textNode = para!.firstChild as Text;
    expect(textNode?.nodeType).toBe(3);

    // Выделение слова в теле + selectionchange, как при протаскивании мышью.
    await act(async () => {
      const range = document.createRange();
      range.setStart(textNode, 0);
      range.setEnd(textNode, 5);
      const selection = window.getSelection()!;
      selection.removeAllRanges();
      selection.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
      await new Promise((resolve) => setTimeout(resolve, 80));
    });
    expect(container.querySelector(".artifact-selection-menu")).toBeTruthy();

    // Вердикт «примечание» — черновик с полем комментария.
    const pick = container.querySelector("button.artifact-ann-pick-comment") as HTMLButtonElement;
    expect(pick).toBeTruthy();
    await act(async () => {
      pick.click();
    });
    const editor = container.querySelector(".artifact-annotation-editor");
    expect(editor).toBeTruthy();
    const field = editor!.querySelector("textarea") as HTMLTextAreaElement;
    expect(field).toBeTruthy();

    // Автофокус поля сворачивает выделение документа и стреляет
    // selectionchange — попап обязан это пережить (регрессия: гас).
    await act(async () => {
      window.getSelection()!.removeAllRanges();
      document.dispatchEvent(new Event("selectionchange"));
      await new Promise((resolve) => setTimeout(resolve, 80));
    });
    expect(container.querySelector(".artifact-annotation-editor")).toBeTruthy();

    // Настоящее свёртывание с фокусом вне попапа — отмена, как клик по документу.
    await act(async () => {
      field.blur();
      document.dispatchEvent(new Event("selectionchange"));
      await new Promise((resolve) => setTimeout(resolve, 80));
    });
    expect(container.querySelector(".artifact-annotation-editor")).toBeNull();
  });

  it("снимает выбор по клику вне метки и попапа", async () => {
    await mount();
    const mark = container.querySelector("mark.artifact-ann") as HTMLElement;
    await act(async () => {
      mark.click();
    });
    expect(container.querySelector(".artifact-note-popover")).toBeTruthy();
    await act(async () => {
      document.body.dispatchEvent(new MouseEvent("mousedown", { bubbles: true }));
    });
    expect(container.querySelector(".artifact-note-popover")).toBeNull();
    expect(container.querySelector("mark.artifact-ann.artifact-ann-active")).toBeNull();
  });

  it("меню выделения работает на данных старого сервера: versions пустой, номер версии — из current_version (регрессия: меню молча не открывалось)", async () => {
    // Ровно то, что отдавал задеплоенный kernel: content есть, версий нет.
    const stale = { ...makeArtifact(), versions: [], current_version: "v1" };
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    await act(async () => {
      root.render(<ArtifactDocument artifact={stale} content={DOC} version={1} />);
    });
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 800));
    });

    const para = [...container.querySelectorAll("p")].find((el) => el.textContent === "Текст раздела.");
    const textNode = para!.firstChild as Text;
    await act(async () => {
      const range = document.createRange();
      range.setStart(textNode, 0);
      range.setEnd(textNode, 5);
      const selection = window.getSelection()!;
      selection.removeAllRanges();
      selection.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
      await new Promise((resolve) => setTimeout(resolve, 80));
    });
    expect(container.querySelector(".artifact-selection-menu")).toBeTruthy();
  });
});
