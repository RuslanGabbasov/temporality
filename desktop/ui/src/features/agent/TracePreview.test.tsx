// @vitest-environment jsdom
/**
 * Превью вызовов инструментов в трассе десктопа (web-desktop-parity): картинка,
 * которую агент видел, и фрагмент записанного файла — как в веб-дебаггере
 * (debugger/src/TraceLayers → TracePreview), но с загрузкой через
 * Tauri-команды `trace_image` / `storage_read_file`.
 *
 * Проверяется мост: без preview или без проекта — ничего не рисуется, каждый
 * вид превью зовёт свою команду с нужными аргументами и складывает ответ в
 * data-URL, а ошибка загрузки превращается в локализованную подпись.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { setDesktopClient } from "../../api/client";
import { MockDesktopClient } from "../../api/mock";
import type { AgentRunTraceEntry } from "../../api/types";
import { setLocale } from "../../i18n";
import { TracePreview } from "./TracePreview";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
Element.prototype.scrollIntoView = Element.prototype.scrollIntoView ?? (() => undefined);

let client: MockDesktopClient;
let calls: { cmd: string; args: Record<string, unknown> }[];
/** Если задано — команды превью падают с этой ошибкой (сценарий недоступности). */
let failWith: string | null;
let root: Root;
let container: HTMLElement;

function entry(partial: Partial<AgentRunTraceEntry>): AgentRunTraceEntry {
  return { occurred_at: "2026-12-29T10:00:00Z", event: "tool.completed", ...partial };
}

beforeEach(() => {
  setLocale("ru");
  client = new MockDesktopClient();
  calls = [];
  failWith = null;
  const original = client.invoke.bind(client);
  client.invoke = (async <T,>(cmd: string, args: Record<string, unknown> = {}): Promise<T> => {
    calls.push({ cmd, args });
    if (failWith !== null && (cmd === "storage_read_file" || cmd === "trace_image")) {
      throw new Error(failWith);
    }
    return original<T>(cmd, args);
  }) as typeof client.invoke;
  setDesktopClient(client);
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(async () => {
  await act(async () => {
    root.unmount();
  });
  container.remove();
  setDesktopClient(null);
});

/** Рендер и ожидание: загрузка картинки — промис в эффекте TracePreviewView. */
async function render(project: string | undefined, traceEntry: AgentRunTraceEntry): Promise<void> {
  await act(async () => {
    root.render(<TracePreview project={project} entry={traceEntry} />);
  });
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 10));
  });
}

function image(): HTMLImageElement | null {
  return container.querySelector("img");
}

describe("превью в трассе", () => {
  it("без preview и без проекта не рисует ничего", async () => {
    await render("proj-reporting", entry({ text: "shell", detail: "exit_code=0" }));
    expect(container.innerHTML, "запись без preview пуста").toBe("");

    await render(undefined, entry({ text: "view_image", preview: { tool: "view_image", arguments: '{"path":"a.png"}' } }));
    expect(container.innerHTML, "без проекта endpoint'ы не адресуются").toBe("");
    expect(calls, "команды не вызывались").toHaveLength(0);
  });

  it("картинка по пути (view_image) зовёт storage_read_file и рисует data-URL", async () => {
    await render(
      "proj-reporting",
      entry({
        text: "view_image",
        preview: { tool: "view_image", arguments: '{"path":"shots/preview.svg"}' },
      }),
    );
    expect(calls).toContainEqual({
      cmd: "storage_read_file",
      args: { project_id: "proj-reporting", area: "workspace", path: "shots/preview.svg" },
    });
    const img = image();
    expect(img, "картинка должна отрисоваться").not.toBeNull();
    expect(img!.getAttribute("src")).toMatch(/^data:image\/svg\+xml;base64,/);
  });

  it("сохранённая originals-картинка зовёт trace_image с именем файла", async () => {
    await render(
      "proj-reporting",
      entry({
        text: "read_file",
        preview: {
          run: "run-7",
          tool: "read_file",
          images: [{ name: "block-0.png", mime_type: "image/png" }],
        },
      }),
    );
    expect(calls).toContainEqual({
      cmd: "trace_image",
      args: { project_id: "proj-reporting", run_id: "run-7", name: "block-0.png" },
    });
    const img = image();
    expect(img, "картинка трассы должна отрисоваться").not.toBeNull();
    expect(img!.getAttribute("src")).toMatch(/^data:/);
  });

  it("ошибка загрузки — подпись из agents.runs.previewFailed, а не пустой блок", async () => {
    failWith = "нет соединения";
    await render(
      "proj-reporting",
      entry({ text: "view_image", preview: { tool: "view_image", arguments: '{"path":"a.png"}' } }),
    );
    expect(image(), "картинки нет").toBeNull();
    expect(container.textContent).toContain("картинка недоступна: нет соединения");
  });
});
