// @vitest-environment jsdom
/**
 * Меню замечания по выделению (§6.4): открытие на живом выделении внутри
 * документа — контракт веб-эталона (перенесён из desktop/ui).
 */

import { act } from "react";
import { useEffect, useRef } from "react";
import { createRoot } from "react-dom/client";
import { describe, expect, it } from "vitest";

import { useFragmentNoteMenu } from "./noteMenu";

// React 19 требует явной отметки тестового окружения для act(...).
;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

function Harness({ enabled }: { enabled: boolean }) {
  const ref = useRef<HTMLDivElement>(null);
  const { menu } = useFragmentNoteMenu({ enabled, rootRef: ref });
  useEffect(() => {
    void menu;
  });
  return (
    <div>
      <div ref={ref} className="root">
        <p>Первый абзац с текстом.</p>
      </div>
      {menu && (
        <div className="menu" data-below={String(menu.below)}>
          {menu.quote}
        </div>
      )}
    </div>
  );
}

describe("useFragmentNoteMenu", () => {
  it("открывается на выделении внутри документа и держится при selectionchange", async () => {
    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    await act(async () => {
      root.render(<Harness enabled />);
    });

    const p = container.querySelector("p")!;
    const range = document.createRange();
    range.setStart(p.firstChild!, 0);
    range.setEnd(p.firstChild!, 6);
    await act(async () => {
      const sel = window.getSelection()!;
      sel.removeAllRanges();
      sel.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
      await new Promise((resolve) => setTimeout(resolve, 30));
      await act(async () => {});
    });
    await act(async () => {});
    expect(container.querySelector(".menu")).toBeTruthy();
    expect(container.querySelector(".menu")?.textContent).toBe("Первый");
    root.unmount();
  });
});
