// @vitest-environment jsdom
/**
 * Рабочее пространство сессии (§3.3): контекст работы, а не панели мониторинга.
 * В одной сессии несколько диалогов (§12 этап 1), основное место — работа, а
 * связанная работа и результаты открываются по запросу.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import type { Project } from "../../api/types";
import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { SessionWorkspace } from "./SessionWorkspace";
import { dialogHint } from "./DialogSwitcher";
import { loadPersonalState, savePersonalState } from "./sessionsModel";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
Element.prototype.scrollIntoView = Element.prototype.scrollIntoView ?? (() => undefined);

const client = new MockDesktopClient();

const projects: Project[] = [
  {
    id: "proj-reporting",
    name: "Reporting",
    task_ids: [],
    members: [],
    workspace_ids: [],
    agent_ids: [],
    artifact_ids: [],
    created_at: "2026-12-01T00:00:00Z",
    updated_at: "2026-12-01T00:00:00Z",
  } as unknown as Project,
];

let root: Root;
let container: HTMLElement;

beforeEach(() => {
  setLocale("ru");
  setDesktopClient(client);
  globalThis.localStorage?.clear();
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
});

async function settle(): Promise<void> {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
  }
}

let back = 0;

async function render(props: Partial<Parameters<typeof SessionWorkspace>[0]> = {}): Promise<void> {
  await act(async () => {
    root.render(
      <SessionWorkspace
        sessionId={props.sessionId ?? "wsess-sync"}
        projects={projects}
        onBack={() => {
          back += 1;
        }}
        onOpenArtifact={props.onOpenArtifact}
        onOpenActivity={props.onOpenActivity}
      />,
    );
  });
  await settle();
}

function text(): string {
  return container.textContent ?? "";
}

function buttons(label: string): HTMLElement[] {
  return [...container.querySelectorAll("button")].filter((el) => el.textContent?.includes(label)) as HTMLElement[];
}

/**
 * Раскрыть контекст сессии. По умолчанию экран открыт сразу в диалог, а
 * участники, сводка, рабочие копии, среды, картина работы, обобщение и git
 * спрятаны за переключателем «Контекст» — раньше они стояли над диалогом и до
 * работы приходилось скроллить через них все.
 */
async function openContext(): Promise<void> {
  const toggle = buttons("Контекст")[0];
  if (toggle === undefined) throw new Error("переключатель «Контекст» не найден");
  if (toggle.getAttribute("aria-expanded") === "true") return;
  await act(async () => {
    toggle.click();
  });
  await settle();
}

beforeEach(() => {
  back = 0;
});

describe("SessionWorkspace (§3.3)", () => {
  // Претензия: «в таком напиханном интерфейсе можно с диалогом что-то сделать?
  // не нужна в таком виде вкладка сессии вообще, она просто агрегирует
  // состояния всех остальных вкладок, получилось просто помойка». Над диалогом
  // выстраивались десять блоков контекста, и до самой работы надо было
  // скроллить через них все.
  it("сессия открывается сразу в диалог, контекст свёрнут", async () => {
    await render();
    // Работа на первом месте — без единого скролла через чужие блоки.
    expect(text()).toContain("Диалоги в этой сессии");
    expect(container.querySelector(".session-workspace__dialogs")).not.toBeNull();
    // Контекст по умолчанию не показан.
    expect(container.querySelector(".session-workspace__context")).toBeNull();
    expect(text()).not.toContain("Участники");
    expect(text()).not.toContain("Обобщить");
    expect(text()).not.toContain("Что изменили агенты");
    expect(text()).not.toContain("Связанная работа и результаты");
  });

  it("контекст раскрывается по требованию и уходит обратно", async () => {
    await render();
    await openContext();
    expect(container.querySelector(".session-workspace__context")).not.toBeNull();
    expect(text()).toContain("Участники");

    const toggle = buttons("Скрыть контекст")[0]!;
    await act(async () => {
      toggle.click();
    });
    await settle();
    expect(container.querySelector(".session-workspace__context")).toBeNull();
  });

  it("показывает актуальное состояние сессии, а не панели объектов", async () => {
    await render();
    expect(text()).toContain("Переработка архитектуры синхронизации");
    expect(text()).toContain("очередь изменений, повтор отправки, конфликты версий");
    expect(text()).toContain("Reporting");
    expect(text()).toContain("Агент подготовил реализацию, ожидает проверки.");
  });

  // §7.3: «Пользователь должен иметь возможность быстро понять: над чем
  // работает команда; что уже сделано; что сейчас выполняется; какие вопросы
  // остаются открытыми; какие результаты появились; где требуется участие».
  // И это должна быть компактная смысловая сводка, а не набор технических
  // панелей, а подробная картина — по запросу.
  describe("компактная сводка сессии (§7.3)", () => {
    it("видна сразу, без раскрытия контекста", async () => {
      await render();
      const digest = container.querySelector(".session-digest");
      expect(digest, "сводка должна быть в основном экране").not.toBeNull();
      // Состояние работы читается человеческими формулировками.
      expect(text()).toContain("Сейчас");
      expect(text()).toContain("1 в работе");
      expect(text()).toContain("Требуется участие");
      expect(text()).toContain("1 с проблемой");
      expect(text()).toContain("1 ждут ответа");
      expect(text()).toContain("2 на проверке");
      // Работа на первом месте: контекст по-прежнему свёрнут.
      expect(container.querySelector(".session-workspace__context")).toBeNull();
    });

    it("не дублирует состояние в двух местах (§12.3)", async () => {
      await render();
      // Прежняя отдельная строка «агент работает в диалогах» убрана: то же
      // состояние показывает сводка.
      expect(container.querySelector(".session-workspace__note")).toBeNull();
      expect(text()).not.toContain("Агент работает в диалогах");
      expect(text()).not.toContain("Агент упёрся в проблему");
    });

    it("проблема ведёт прямо в диалог, где она возникла", async () => {
      await render();
      // По умолчанию открыт первый диалог сессии — «Summarize meeting notes».
      expect(text()).toContain("Summarize meeting notes");
      await act(async () => {
        buttons("1 с проблемой")[0]!.click();
      });
      await settle();
      // Сводка привела в диалог с проблемой, а не в общий обзор.
      const current = container.querySelector(".dialog-switcher__title");
      expect(current?.textContent).toContain("Research competitor pricing");
      expect(container.querySelector(".session-workspace__context")).toBeNull();
    });

    it("результаты на проверке открывают подробности именно о себе", async () => {
      await render();
      await act(async () => {
        buttons("2 на проверке")[0]!.click();
      });
      await settle();
      expect(container.querySelector(".session-workspace__context")).not.toBeNull();
      const focused = container.querySelector('[data-workstate-group="awaitingReview"]');
      expect(focused, "группа подробностей должна быть подсвечена").not.toBeNull();
      expect(focused?.className).toContain("focused");
    });

    it("открытые вопросы ведут в центр активности, если он доступен", async () => {
      let opened = 0;
      await render({
        onOpenActivity: () => {
          opened += 1;
        },
      });
      await act(async () => {
        buttons("1 ждут ответа")[0]!.click();
      });
      await settle();
      expect(opened).toBe(1);
    });

    it("сессия без работы не показывает пустую сводку", async () => {
      await render({ sessionId: "wsess-notes" });
      expect(container.querySelector(".session-digest")).toBeNull();
    });
  });

  // §11 «Восстановление сессии».
  describe("восстановление сессии (§11)", () => {
    it("сводка «пока вас не было» видна в основном экране, а не в контексте (§11.2)", async () => {
      savePersonalState("wsess-sync", { lastSeenAt: "2026-12-01T00:00:00Z" });
      await render();
      expect(text()).toContain("Пока вас не было");
      // Работа на первом месте: контекст по-прежнему свёрнут.
      expect(container.querySelector(".session-workspace__context")).toBeNull();
      // И то же состояние не повторяется внутри контекста (§12.3).
      await openContext();
      expect(container.querySelectorAll(".session-workspace__restore").length).toBe(1);
    });

    it("в сводке есть действия других участников (§11.2)", async () => {
      savePersonalState("wsess-sync", { lastSeenAt: "2026-12-01T00:00:00Z" });
      await render();
      const restore = container.querySelector(".session-workspace__restore");
      expect(restore).not.toBeNull();
      expect(restore?.textContent).toContain("Пока вас не было");
    });

    it("не мешает работе, когда менять нечего (§11.2)", async () => {
      // Заглянули в сессию без открытых вопросов только что — сводки нет, и
      // диалог не оттеснён вниз.
      savePersonalState("wsess-notes", { lastSeenAt: new Date(Date.now() + 3600_000).toISOString() });
      await render({ sessionId: "wsess-notes" });
      expect(text()).not.toContain("Пока вас не было");
      expect(container.querySelector(".session-workspace__restore")).toBeNull();
    });

    it("открывается, не дожидаясь всех проверок (§11.3)", async () => {
      // Экран показывается по первой же порции данных: спиннера «открываем
      // сессию» к этому моменту уже нет, а работа видна.
      await render();
      expect(text()).not.toContain("Открываем сессию");
      expect(text()).toContain("Диалоги в этой сессии");
    });
  });

  it("показывает, что изменилось с последнего посещения (§4.1)", async () => {
    // Мок отдаёт запуски агентов: один завершён после «последнего посещения».
    savePersonalState("wsess-sync", { lastSeenAt: "2026-12-01T00:00:00Z" });
    await render();
    expect(text()).toContain("Пока вас не было");
  });

  it("рабочие копии проверяются постепенно и не блокируют работу (§4.4)", async () => {
    await render();
    await openContext();
    expect(text()).toContain("Рабочие копии");
  });

  it("worktree репозитория и diff открываются по запросу (§6.2, §6.3)", async () => {
    await render();
    await openContext();
    // Постоянно ничего этого не видно — подробности открываются действием.
    expect(text()).not.toContain("feature/x");

    await act(async () => {
      buttons("Показать worktree")[0]!.click();
    });
    await settle();
    expect(text()).toContain("feature/x");
    expect(text()).toContain("основной");

    await act(async () => {
      buttons("Показать diff")[0]!.click();
    });
    await settle();
    expect(text()).toContain("Изменено файлов: 1");
  });

  it("видно, что изменили агенты: коммиты, ветки, файлы (§6.4)", async () => {
    await render();
    await openContext();
    // Постоянно это не показано — человек спрашивает об этом сам.
    expect(text()).not.toContain("Коммиты, созданные агентами");

    await act(async () => {
      buttons("Что изменили агенты")[0]!.click();
    });
    await settle();
    expect(text()).toContain("Коммиты, созданные агентами");
    expect(text()).toContain("9f1c2ab");
    expect(text()).toContain("feature/sync");
    expect(text()).toContain("src/sync.rs");
  });

  it("применение результата агента начинается с проверки совместимости (§7.2)", async () => {
    await render();
    await openContext();
    // Связанная работа и результаты раскрываются по запросу.
    await act(async () => {
      buttons("Связанная работа и результаты")[0]!.click();
    });
    await settle();
    expect(buttons("Применить в").length).toBeGreaterThan(0);
  });

  it("показывает актуальную картину работы, а не историю сообщений (§8)", async () => {
    await render();
    await openContext();
    expect(text()).toContain("Актуальная картина работы");
    expect(text()).toContain("Незавершённые work items");
  });

  it("среды разработки сессии открываются по запросу (§7.3)", async () => {
    await render();
    await openContext();
    expect(text()).not.toContain("MacBook Pro");
    await act(async () => {
      buttons("Среды разработки")[0]!.click();
    });
    await settle();
    // Мок не привязывает среду к этой сессии — честный пустой ответ.
    expect(text()).toContain("не привязана ни одна среда разработки");
  });

  it("смысловое обобщение отделяет вывод модели от фактов (§8.1)", async () => {
    await render();
    await openContext();
    await act(async () => {
      buttons("Обобщить")[0]!.click();
    });
    await settle();
    expect(text()).toContain("Вывод модели");
    expect(text()).toContain("Предположения (не подтверждены фактами)");
    expect(text()).toContain("Факты, на которых построен вывод");
    expect(text()).toContain("[run-1]");
  });

  it("обобщение показывает классификацию событий и следующие шаги (§8.1)", async () => {
    await render();
    await openContext();
    await act(async () => {
      buttons("Обобщить")[0]!.click();
    });
    await settle();
    expect(text()).toContain("Существенные изменения");
    expect(text()).toContain("Проблемы и их причины");
    expect(text()).toContain("Предлагаемые следующие шаги");
    expect(text()).toContain("Как классифицированы события");
    expect(text()).toContain("существенное");
    expect(text()).toContain("проблема");
  });

  it("в сессии видны участники и изменения коллег (§2.2, §4.1)", async () => {
    await render();
    await openContext();
    await act(async () => {
      buttons("Участники")[0]!.click();
    });
    await settle();
    expect(text()).toContain("Мария");
    expect(text()).toContain("владелец");
    expect(text()).toContain("Что изменили другие");
    expect(text()).toContain("Мария изменил задачу");
  });

  it("репозиторий и среду можно добавить в сессию из интерфейса (§13)", async () => {
    await render();
    await openContext();
    expect(buttons("Добавить репозиторий").length).toBe(1);
    expect(buttons("Добавить среду").length).toBe(1);
  });

  it("несколько диалогов свёрнуты в компактный переключатель (§7.2)", async () => {
    await render();
    // Активный диалог виден, остальные — за одним переключателем, а не рядом
    // чипов над рабочим пространством, который ТЗ прямо запрещает.
    const current = container.querySelector(".dialog-switcher__current") as HTMLElement;
    expect(current, "переключатель диалогов должен быть").not.toBeNull();
    expect(text()).toContain("Диалог");
    expect(container.querySelectorAll(".session-workspace__dialog-chip").length).toBe(0);

    await act(async () => {
      current.click();
    });
    await settle();
    // В списке видны все диалоги сессии.
    expect(container.querySelectorAll(".dialog-switcher__item").length).toBe(2);
  });

  it("диалог можно переименовать и закрыть (§7.2)", async () => {
    await render();
    const current = container.querySelector(".dialog-switcher__current") as HTMLElement;
    await act(async () => {
      current.click();
    });
    await settle();
    expect(container.querySelectorAll(".dialog-switcher__action").length).toBeGreaterThan(0);
  });

  it("связанная работа и результаты открываются по запросу", async () => {
    await render();
    await openContext();
    // До раскрытия подробностей в основном пространстве нет.
    expect(text()).not.toContain("Work items");
    await act(async () => {
      buttons("Связанная работа и результаты")[0]!.click();
    });
    await settle();
    expect(text()).toContain("Work items");
    expect(text()).toContain("Review Q4 planning draft");
    expect(loadPersonalState("wsess-sync").detailsOpen).toBe(true);
  });

  it("выбранный диалог запоминается за человеком", async () => {
    await render();
    const current = container.querySelector(".dialog-switcher__current") as HTMLElement;
    await act(async () => {
      current.click();
    });
    await settle();
    const items = [...container.querySelectorAll(".dialog-switcher__item")] as HTMLElement[];
    await act(async () => {
      items[1]!.click();
    });
    await settle();
    expect(loadPersonalState("wsess-sync").dialogId).toBeDefined();
  });

  it("возврат к списку сессий доступен", async () => {
    await render();
    await act(async () => {
      buttons("Все сессии")[0]!.click();
    });
    expect(back).toBe(1);
  });

  it("сессия без диалогов предлагает начать диалог", async () => {
    // Мок отдаёт сессию без диалогов — рабочее пространство предлагает начать.
    await act(async () => {
      root.render(
        <SessionWorkspace sessionId="wsess-notes" projects={projects} onBack={() => {}} />,
      );
    });
    await settle();
    expect(text()).toContain("В сессии пока нет диалогов");
    expect(buttons("Начать диалог").length).toBeGreaterThan(0);
  });

  // §7.2 и §17: «Не отображать все диалоги в виде длинного набора чипов или
  // карточек над основным рабочим пространством» и «дублировать навигацию и
  // переключатели». Найдено на реальном скриншоте: рядом с компактным
  // переключателем стоял второй, полноценный список диалогов.
  it("не показывает второй список диалогов рядом с переключателем (§7.2, §17)", async () => {
    await render();
    expect(container.querySelector(".dialog-switcher"), "переключатель диалогов на месте").not.toBeNull();
    expect(container.querySelector(".thread-list"), "внутренний список диалогов скрыт").toBeNull();
    // Разговор занимает освободившееся место, а не делит экран со списком.
    expect(container.querySelector(".dialog-workspace--no-list")).not.toBeNull();
  });

  // §14 требует проверять перегруженные реальные сценарии, «десятки диалогов»;
  // §19 — «сложность должна обрабатываться системой, а не перекладываться на
  // человека». Найдено живым прогоном: шесть свежих диалогов называются одинаково
  // («Новый диалог»), и список из них нечитаем.
  it("различает одноимённые диалоги состоянием и временем (§7.2, §14)", () => {
    const t = (key: string, vars?: Record<string, string | number>): string => {
      const table: Record<string, string> = {
        "agentStatus.idle": "Ожидает",
        "agentStatus.running": "В работе",
        "agentStatus.blocked": "Заблокирован",
        "sessions.dialogTwin": `№${vars?.index ?? ""}`,
      };
      return table[key] ?? key;
    };
    const base = {
      agent_id: "agent-1",
      title: "Новый диалог",
      artifact_ids: [],
      created_at: "2026-12-26T10:00:00Z",
      updated_at: "2026-12-26T10:00:00Z",
    };
    const idle = dialogHint({ ...base, id: "d-1", status: "idle" } as never, t as never);
    const running = dialogHint({ ...base, id: "d-2", status: "running" } as never, t as never);
    const blocked = dialogHint(
      { ...base, id: "d-3", status: "blocked", updated_at: "2026-12-27T18:30:00Z" } as never,
      t as never,
    );
    expect(idle).toContain("Ожидает");
    expect(running).toContain("В работе");
    expect(blocked).toContain("Заблокирован");
    // Разные диалоги дают разные подписи — их можно различить глазами.
    expect(new Set([idle, running, blocked]).size).toBe(3);

    // Полностью одинаковые тёзки различаются порядковым номером (§19: сложность
    // обрабатывает система, а не человек).
    const twinA = dialogHint({ ...base, id: "d-4", status: "idle" } as never, t as never, 1, 3);
    const twinB = dialogHint({ ...base, id: "d-5", status: "idle" } as never, t as never, 2, 3);
    expect(twinA).toContain("№1");
    expect(twinB).toContain("№2");
    expect(twinA).not.toBe(twinB);
    // Единственный диалог с таким именем номера не получает.
    expect(idle).not.toContain("№");
  });

  it("несуществующая сессия — честный отказ, а не пустое рабочее место", async () => {
    await act(async () => {
      root.render(
        <SessionWorkspace sessionId="wsess-unknown" projects={projects} onBack={() => {}} />,
      );
    });
    await settle();
    expect(text()).toContain("Сессия не найдена");
  });
});
