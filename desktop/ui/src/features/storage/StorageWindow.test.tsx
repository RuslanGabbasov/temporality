// @vitest-environment jsdom
/**
 * Браузер хранилища в отдельном окне (§7 sandbox-storage): проект и область
 * из сводки, выгрузка каталога, превью текста, скачивание и поиск. Заодно
 * фиксирует конвенцию вызова команд: имена аргументов — snake_case (так
 * объявлены все команды десктопа).
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { StorageWindow, formatBytes } from "./StorageWindow";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const client = new MockDesktopClient();

let root: Root;
let container: HTMLElement;
let calls: Array<{ cmd: string; args: Record<string, unknown> }>;

/** Текст в base64 — так ядро отдаёт содержимое файла. */
function toBase64(text: string): string {
  const bytes = new TextEncoder().encode(text);
  let binary = "";
  for (const byte of bytes) binary += String.fromCharCode(byte);
  return btoa(binary);
}

const OVERVIEW = {
  projects: [
    { project: "omni", workspace_bytes: 2048, workspace_files: 3, cache_bytes: 512 },
  ],
};

const ENTRIES = {
  entries: [
    { name: "reports", path: "reports", dir: true, bytes: 0, entries: 2 },
    { name: "summary.md", path: "summary.md", dir: false, bytes: 42, mod_at: "2026-12-28T10:00:00Z" },
  ],
};

function wireClient(): void {
  calls = [];
  const original = client.invoke.bind(client);
  client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
    calls.push({ cmd, args: args ?? {} });
    if (cmd === "storage_overview") return OVERVIEW as T;
    if (cmd === "storage_list_dir") return ENTRIES as T;
    if (cmd === "storage_read_file") {
      return { path: "summary.md", mime_type: "text/markdown", size: 42, base64: toBase64("# Сводка\n\nТекст отчёта") } as T;
    }
    if (cmd === "storage_search") {
      return { results: [{ path: "summary.md", area: "workspace", bytes: 42, mod_at: "2026-12-28T10:00:00Z", dir: false }], truncated: false, elapsed_ms: 3 } as T;
    }
    if (cmd === "storage_save_file") return "/Downloads/summary.md" as T;
    return original<T>(cmd, args);
  }) as typeof client.invoke;
}

beforeEach(() => {
  setLocale("ru");
  wireClient();
  setDesktopClient(client);
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
  setDesktopClient(null);
});

async function settle(): Promise<void> {
  for (let i = 0; i < 6; i += 1) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 15));
    });
  }
}

async function render(props: { initial?: { project?: string; area?: "workspace" | "cache"; path?: string } } = {}): Promise<void> {
  await act(async () => {
    root.render(<StorageWindow initial={props.initial} />);
  });
  await settle();
}

function buttons(label: string): HTMLElement[] {
  return [...container.querySelectorAll("button")].filter((el) => el.textContent?.includes(label)) as HTMLElement[];
}

function text(): string {
  return container.textContent ?? "";
}

describe("браузер хранилища (§7)", () => {
  it("человекочитаемые размеры", () => {
    expect(formatBytes(42)).toBe("42 B");
    expect(formatBytes(2048)).toBe("2.0 KB");
    expect(formatBytes(5 * 1024 * 1024)).toBe("5.0 MB");
  });

  it("показывает проект, область и содержимое папки", async () => {
    await render();
    expect(text()).toContain("omni");
    expect(text()).toContain("Рабочие файлы");
    expect(text()).toContain("reports");
    expect(text()).toContain("summary.md");
    expect(text()).toContain("42 B");
    const dir = calls.find((call) => call.cmd === "storage_list_dir");
    // Конвенция ядра: имена аргументов — snake_case.
    expect(dir?.args).toMatchObject({ project_id: "omni", area: "workspace", path: "" });
  });

  it("клик по файлу открывает превью текста", async () => {
    await render();
    await act(async () => {
      buttons("summary.md")[0]!.click();
    });
    await settle();
    expect(calls.some((call) => call.cmd === "storage_read_file")).toBe(true);
    expect(text()).toContain("Текст отчёта");
  });

  it("скачивание сохраняет файл в «Загрузки» и говорит куда", async () => {
    await render();
    await act(async () => {
      const download = container.querySelector('button[aria-label="Скачать"]') as HTMLButtonElement;
      download.click();
    });
    await settle();
    const saved = calls.find((call) => call.cmd === "storage_save_file");
    expect(saved?.args).toMatchObject({ project_id: "omni", area: "workspace", path: "summary.md" });
    expect(text()).toContain("Сохранено: /Downloads/summary.md");
  });

  it("поиск по именам файлов показывает хиты", async () => {
    await render();
    const input = container.querySelector('input[aria-label="Поиск по именам файлов"]') as HTMLInputElement;
    // Значение — через нативный сеттер: иначе трекер значения React решит,
    // что ничего не менялось, и не вызовет onValueChange.
    const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      setValue.call(input, "summ");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      buttons("Найти")[0]!.click();
    });
    await settle();
    expect(text()).toContain("Найдено: 1");
    expect(text()).toContain("summary.md");
  });
});
