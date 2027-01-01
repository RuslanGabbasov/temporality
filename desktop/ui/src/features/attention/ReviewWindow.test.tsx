// @vitest-environment jsdom
/**
 * Отдельное окно согласования: тулбар решения, версии, отправка решения тем
 * же маршрутом, что из очереди (review_artifact), и закрытие окна после
 * отправки. Примечания к фрагментам — модель веба (§6.4), хук общий.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import type { Artifact } from "../../api/types";
import { ReviewWindow } from "./ReviewWindow";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const client = new MockDesktopClient();

let root: Root;
let container: HTMLElement;
let calls: Array<{ cmd: string; args: Record<string, unknown> }>;

const ARTIFACT: Artifact = {
  id: "art-1",
  kind: "report",
  title: "Сводка встречи по бюджету",
  created_at: "2026-12-27T11:00:00Z",
  created_by: "agent-1",
  current_version: "v2",
  review_state: "pending",
  versions: [
    { id: "v1", version: 1, summary: "Первичная сводка", created_at: "2026-12-26T09:00:00Z" },
    { id: "v2", version: 2, summary: "Сводка с правками отдела финансов", created_at: "2026-12-27T11:00:00Z" },
  ],
};

function wireClient(): void {
  calls = [];
  const original = client.invoke.bind(client);
  client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
    calls.push({ cmd, args: args ?? {} });
    if (cmd === "get_artifact") return { ...ARTIFACT, content: ARTIFACT.versions[1]!.summary } as T;
    if (cmd === "list_artifact_annotations") return [] as T;
    if (cmd === "review_artifact") return { ...ARTIFACT, review_state: "approved" } as T;
    if (cmd === "close_window") return null as T;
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

async function render(): Promise<void> {
  await act(async () => {
    root.render(<ReviewWindow artifactId="art-1" />);
  });
  await settle();
}

function buttons(label: string): HTMLElement[] {
  return [...container.querySelectorAll("button")].filter((el) => el.textContent?.trim() === label) as HTMLElement[];
}

function text(): string {
  return container.textContent ?? "";
}

describe("окно согласования (многооконность)", () => {
  it("документ и тулбар решения — без навигационных панелей", async () => {
    await render();
    expect(text()).toContain("Сводка встречи по бюджету");
    expect(text()).toContain("Сводка с правками отдела финансов");
    expect(buttons("Согласовать").length).toBe(1);
    expect(buttons("На доработку").length).toBe(1);
    expect(buttons("Отклонить").length).toBe(1);
    expect(buttons("Закрыть").length).toBe(1);
    // Примечания скрыты по умолчанию: свёрнутая полоска-шеврон вместо рейла.
    expect(container.querySelector(".review__rail--collapsed"), "рейл свёрнут по умолчанию").not.toBeNull();
    expect(container.querySelector(".review__rail:not(.review__rail--collapsed)"), "рейл не раскрыт").toBeNull();
    // Две версии фикстуры — переключатель на месте.
    expect(container.querySelectorAll(".review__version").length).toBe(2);
  });

  it("переключение версий меняет показанный документ", async () => {
    await render();
    await act(async () => {
      buttons("версия 1")[0]!.click();
    });
    await settle();
    expect(text()).toContain("Первичная сводка");
    expect(text()).not.toContain("Сводка с правками отдела финансов");
  });

  it("решение уходит тем же маршрутом (review_artifact), окно закрывается", async () => {
    await render();
    await act(async () => {
      buttons("Согласовать")[0]!.click();
    });
    await settle();
    const review = calls.find((call) => call.cmd === "review_artifact");
    expect(review).toBeDefined();
    const cmd = review!.args.cmd as { artifact_id?: string; action?: string };
    expect(cmd.artifact_id).toBe("art-1");
    expect(cmd.action).toBe("approve");
    expect(calls.some((call) => call.cmd === "close_window"), "окно закрылось после решения").toBe(true);
    // Ошибка решения не молчит: показывается в окне.
    expect(text()).not.toContain("Не удалось отправить решение");
  });

  it("не найденный артефакт — честная ошибка, а не пустой экран", async () => {
    const original = client.invoke.bind(client);
    client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
      if (cmd === "get_artifact") throw new Error("not found");
      return original<T>(cmd, args);
    }) as typeof client.invoke;
    // Чужой id: в mock-режиме ошибка загрузки уводит в демо-фикстуры —
    // известный id «найдётся» и экран ошибки не покажется.
    await act(async () => {
      root.render(<ReviewWindow artifactId="art-missing-999" />);
    });
    await settle();
    expect(text()).toContain("Артефакт не загрузился");
  });

  it("тулбар двухстрочный: название, тип и дата; машинный id рана не показывается", async () => {
    const original = client.invoke.bind(client);
    client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
      // created_by без пользователя — id рана фонового задания (kernel:
      // OriginUser пуст → OriginRun) — сырой id в тулбаре не нужен.
      if (cmd === "get_artifact") return { ...ARTIFACT, created_by: "bgtask-8d6c4b2a-run" } as T;
      return original<T>(cmd, args);
    }) as typeof client.invoke;
    await render();
    expect(container.querySelector(".review__bar-meta"), "метаданные второй строкой").not.toBeNull();
    expect(text()).not.toContain("bgtask-8d6c4b2a-run");
    expect(text()).toContain("2026"); // дата создания видна
  });

  it("рейл примечаний: скрыт по умолчанию, тоггл — в самой панели, не в тулбаре", async () => {
    await render();
    // Свёрнутая полоска с шевроном раскрытия; в тулбаре кнопки примечаний нет.
    const collapsed = container.querySelector(".review__rail--collapsed");
    expect(collapsed, "свёрнутая полоска на месте").not.toBeNull();
    const expand = collapsed!.querySelector('button[aria-label="Показать примечания"]') as HTMLButtonElement | null;
    expect(expand, "шеврон раскрытия — в полоске").not.toBeNull();
    expect(expand!.getAttribute("title"), "в подсказке — счётчик примечаний").toBe("Примечания (0)");
    const actions = container.querySelector(".review__bar-actions");
    expect(actions?.textContent ?? "").not.toContain("Примечания");
    // Раскрытие — обычный рейл с заголовком и тогглом внутри панели.
    await act(async () => {
      expand!.click();
    });
    const rail = container.querySelector(".review__rail:not(.review__rail--collapsed)");
    expect(rail, "рейл раскрылся").not.toBeNull();
    expect(rail!.textContent).toContain("Примечания (0)");
    const hide = rail!.querySelector('button[aria-label="Скрыть примечания"]') as HTMLButtonElement | null;
    expect(hide, "шеврон сворачивания — в шапке рейла").not.toBeNull();
    await act(async () => {
      hide!.click();
    });
    expect(container.querySelector(".review__rail--collapsed"), "рейл сворачивается обратно").not.toBeNull();
  });

  it("оглавление документа: разделы на месте, клик прокручивает", async () => {
    const original = client.invoke.bind(client);
    const doc = ["# Сводка", "", "Вводный абзац.", "", "## Бюджет", "", "Цифры.", "", "## Итоги", "", "Планы."].join("\n");
    client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
      // Без summary контентом становится content — он и попадает в outline.
      if (cmd === "get_artifact") {
        return { ...ARTIFACT, content: doc, versions: [{ id: "v2", version: 2, created_at: ARTIFACT.created_at }] } as T;
      }
      return original<T>(cmd, args);
    }) as typeof client.invoke;
    const scrollTo = vi.fn();
    window.scrollTo = scrollTo as typeof window.scrollTo;
    await render();
    const items = [...container.querySelectorAll<HTMLElement>(".artifact-outline-item")];
    expect(items.map((el) => el.textContent)).toEqual(["Сводка", "Бюджет", "Итоги"]);
    // Вспомогательные панели фланкируют текст: оглавление слева, примечания справа.
    const body = container.querySelector(".review__body");
    const children = body ? [...body.children] : [];
    const outline = children.findIndex((el) => el.classList.contains("artifact-outline"));
    const rail = children.findIndex((el) => el.classList.contains("review__rail"));
    const content = children.findIndex((el) => el.classList.contains("review__content"));
    expect(outline).toBeGreaterThan(-1);
    expect(outline).toBeLessThan(content);
    expect(content).toBeLessThan(rail);
    // jsdom без раскладки: у заголовка нулевой rect — общий jumpToHeading
    // выходит раньше скролла, мокаем как эталонные тесты ui-core.
    const heading = container.querySelector(".review__content h2") as HTMLElement;
    vi.spyOn(heading, "getBoundingClientRect").mockReturnValue({
      top: 500,
      bottom: 560,
      width: 100,
      height: 60,
      left: 0,
      right: 100,
      x: 0,
      y: 500,
      toJSON: () => "",
    } as DOMRect);
    await act(async () => {
      items.find((el) => el.textContent === "Бюджет")!.click();
    });
    expect(scrollTo).toHaveBeenCalledOnce();
  });

  it("presentation-блок в контенте рисуется живой презентацией, а не кодом", async () => {
    const original = client.invoke.bind(client);
    const ir = { title: "Итоги", content: [{ type: "heading", content: "План", props: { level: 2 } }] };
    const fence = ["```presentation", JSON.stringify(ir), "```"].join("\n");
    client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
      if (cmd === "get_artifact") {
        return {
          ...ARTIFACT,
          content: `${fence}\n\nПосле презентации.`,
          versions: [{ id: "v2", version: 2, created_at: ARTIFACT.created_at }],
        } as T;
      }
      return original<T>(cmd, args);
    }) as typeof client.invoke;
    await render();
    expect(container.querySelector(".presentation-view"), "презентация отрендерена").not.toBeNull();
    expect(container.querySelector(".presentation-heading")?.textContent).toBe("План");
    expect(text()).toContain("После презентации.");
    expect(text()).not.toContain("```presentation");
  });

  it("артефакт без записей версий: селект-меню примечаний работает по current_version", async () => {
    // Артефакты, созданные до версионирования, приходят с versions:[] и
    // current_version «v2»: shown?.version — undefined, и хук меню раньше
    // молча отключался («выделяю текст — меню не появляется»). Номер версии
    // вычисляется из current_version, как в вебе (?? 1).
    const original = client.invoke.bind(client);
    client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
      if (cmd === "get_artifact") {
        return {
          ...ARTIFACT,
          content: "Документ без записей версий. Фрагмент для выделения.",
          versions: [],
        } as T;
      }
      return original<T>(cmd, args);
    }) as typeof client.invoke;
    await render();
    const paragraph = container.querySelector(".review__content p");
    expect(paragraph, "текст документа отрендерен").not.toBeNull();
    const range = document.createRange();
    range.setStart(paragraph!.firstChild!, 0);
    range.setEnd(paragraph!.firstChild!, 8);
    await act(async () => {
      const selection = window.getSelection()!;
      selection.removeAllRanges();
      selection.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
      await new Promise((resolve) => setTimeout(resolve, 30));
    });
    await act(async () => {});
    expect(container.querySelector(".artifact-selection-menu"), "меню вердиктов у выделения открылось").not.toBeNull();
    const listed = calls.find((call) => call.cmd === "list_artifact_annotations");
    expect(listed?.args).toMatchObject({ version: 2 });
  });
});
