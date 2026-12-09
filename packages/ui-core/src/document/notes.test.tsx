// @vitest-environment jsdom
/**
 * Попап создания замечания по выделению (§6.4): выбор вердикта → черновик с
 * цитатой — контракт веб-эталона (Artifacts.tsx), общий для обоих клиентов.
 */

import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it } from "vitest";

import { FragmentNotePopup, fragmentNoteFields } from "./notes";
import type { FragmentNoteDraft, FragmentNoteMenu } from "./noteMenu";

// React 19 требует явной отметки тестового окружения для act(...).
;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const MENU: FragmentNoteMenu = { x: 10, y: 20, below: false, quote: "Цитата", start: 0, end: 6, seq: 0 };

const TITLES: Record<string, string> = {
  comment: "Примечание",
  change: "Предложить правку",
  approve: "Одобрить фрагмент",
  reject: "Отклонить фрагмент",
};

function Harness() {
  const [draft, setDraft] = useState<FragmentNoteDraft | null>(null);
  return (
    <FragmentNotePopup
      menu={MENU}
      draft={draft}
      setDraft={setDraft}
      kindLabel={(kind) => TITLES[kind] ?? kind}
      icons={{ comment: "💬", change: "✏", approve: "✓", reject: "✗" }}
    >
      <button type="button" className="save">
        Сохранить
      </button>
    </FragmentNotePopup>
  );
}

let root: Root | undefined;
let container: HTMLDivElement | undefined;

async function mount() {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  await act(async () => {
    root!.render(<Harness />);
  });
}

afterEach(async () => {
  await act(async () => {
    root?.unmount();
  });
  container?.remove();
  root = undefined;
  container = undefined;
});

describe("FragmentNotePopup", () => {
  it("фаза вердиктов: четыре кнопки-иконки с именами вердиктов", async () => {
    await mount();
    const picks = [...container!.querySelectorAll("button.artifact-ann-pick")];
    expect(picks.map((button) => button.getAttribute("title"))).toEqual([
      "Примечание",
      "Предложить правку",
      "Одобрить фрагмент",
      "Отклонить фрагмент",
    ]);
    // Меню у выделения: те же координаты, что у контроллера.
    const menu = container!.querySelector(".artifact-selection-menu") as HTMLElement;
    expect(menu.style.left).toBe("10px");
    expect(menu.style.top).toBe("20px");
  });

  it("клик по вердикту открывает черновик с цитатой и комментарием", async () => {
    await mount();
    await act(async () => {
      (container!.querySelector("button.artifact-ann-pick-comment") as HTMLButtonElement).click();
    });
    const editor = container!.querySelector(".artifact-annotation-editor");
    expect(editor).toBeTruthy();
    expect(editor!.querySelector(".artifact-annotation-editor-title")!.textContent).toBe("Примечание");
    expect(editor!.querySelector("blockquote")!.textContent).toBe("Цитата");
    // У примечания одно поле — комментарий; «замена» появляется только у правки.
    expect(editor!.querySelectorAll("textarea.artifact-annotation-field").length).toBe(1);
    // Кнопки действий платформы — в фазе черновика.
    expect(editor!.querySelector("button.save")).toBeTruthy();
  });

  it("поля формы зависят от вердикта", () => {
    expect(fragmentNoteFields("change")).toEqual(["replacement", "comment"]);
    expect(fragmentNoteFields("comment")).toEqual(["comment"]);
    expect(fragmentNoteFields("approve")).toEqual([]);
    expect(fragmentNoteFields("reject")).toEqual([]);
  });
});
