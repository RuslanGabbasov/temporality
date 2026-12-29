// @vitest-environment jsdom
/**
 * «Неудобно отвечать на HITL-запросы агента: варианты ответов скрыты под
 * спойлером, а когда его разворачиваешь, текст дублируется дважды, ещё и
 * ответы не работают — пишет "Ответ сохранён и уйдёт при восстановлении
 * связи", хотя связь есть.»
 *
 * Здесь проверяется сама карточка запроса: варианты видны сразу, текст не
 * повторяется, а выбранный вариант уходит агенту вместе с решением.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { waitingStore } from "./store";
import type { WaitingItem } from "./aggregate";
import { AttentionPanel } from "./AttentionPanel";
import { AttentionCard } from "./AttentionCard";
import type { HITLRequest } from "../../api/types";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let client: MockDesktopClient;
let root: Root;
let container: HTMLElement;
let decisions: { decision: string; response?: string }[] = [];

const OPTIONS = [
  "−5 остаётся: добавить тесты, затем ревью перевыставит 10",
  "Отсрочить B3 отдельной задачей и вернуть vote 10 сейчас",
  "Признать B3 неприменимым к UI-механике этого PR и вернуть 10",
];

const REQUEST: HITLRequest = {
  id: "approval-3674",
  requester: "reviewer",
  reason: "PR 3674: подтверждаете ли vote −5 из-за невыполненного DoD B3?",
  effect_summary: "Авто-ревью PR 3674 SuperApp, гейт дедупа поймал новый код.",
  affected_resources: OPTIONS,
  risks: ["R2"],
  reviewer_summaries: [],
  risk: "R2",
  created_at: "2026-12-29T23:19:00Z",
  critical: false,
};

const item = {
  id: "hitl:approval-3674",
  kind: "hitl",
  title: REQUEST.reason,
  detail: REQUEST.effect_summary,
  created_at: REQUEST.created_at,
  resolved: false,
  request: REQUEST,
  link: { request_id: REQUEST.id },
} as unknown as WaitingItem;

beforeEach(() => {
  setLocale("ru");
  decisions = [];
  client = new MockDesktopClient();
  const original = client.invoke.bind(client);
  client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
    if (cmd === "respond_to_hitl" || cmd === "decide_hitl") {
      const cmdArgs = args?.cmd as { decision?: { decision?: string; response?: string } } | undefined;
      decisions.push({
        decision: String(cmdArgs?.decision?.decision ?? ""),
        response: cmdArgs?.decision?.response,
      });
      return { status: "applied", request_id: REQUEST.id } as T;
    }
    return original<T>(cmd, args);
  }) as typeof client.invoke;
  // Запрос должен быть и в списке HITL клиента: стор сверяется с сервером
  // перед отправкой (H-09) и без него решение ушло бы мимо ядра.
  const internals = client as unknown as { hitl: { request: HITLRequest; state: string }[] };
  internals.hitl = [{ request: REQUEST, state: "pending" }, ...internals.hitl];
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

async function seed(items: WaitingItem[]): Promise<void> {
  const store = waitingStore as unknown as {
    state: { loading: boolean; items: WaitingItem[]; error?: string; notice: null };
    listeners: Set<() => void>;
  };
  store.state = { loading: false, items, error: undefined, notice: null };
  for (const listener of store.listeners) listener();
  await settle();
}

async function renderPanel(): Promise<void> {
  await act(async () => {
    root.render(<AttentionPanel onClose={() => undefined} onOpenSession={() => undefined} />);
  });
  await settle();
}

function text(): string {
  return container.textContent ?? "";
}

function buttons(label: string): HTMLElement[] {
  return [...container.querySelectorAll("button")].filter((el) => el.textContent?.trim() === label) as HTMLElement[];
}

describe("ответ на вопрос агента без лишних движений", () => {
  it("варианты ответа видны сразу, без раскрытия строки", async () => {
    // Сначала рендер: монтирование перечитывает очередь с сервера, и только
    // после этого в стор кладётся проверяемый запрос.
    await renderPanel();
    await seed([item]);

    for (const option of OPTIONS) {
      expect(buttons(option).length, `вариант «${option}» доступен без спойлера`).toBe(1);
    }
    expect(container.querySelector(".attention__quick-options"), "блок вариантов на экране").not.toBeNull();
  });

  it("нажатие на вариант отправляет агенту именно его", async () => {
    await renderPanel();
    await seed([item]);

    await act(async () => buttons(OPTIONS[1]!)[0]!.click());
    await settle();

    expect(decisions.length, "решение отправлено").toBe(1);
    expect(decisions[0]!.response, "агенту ушёл выбранный вариант, а не просто «согласовать»").toBe(OPTIONS[1]);
    expect(decisions[0]!.decision).toBe("approve");
  });

  it("текст запроса не дублируется в раскрытой карточке", async () => {
    await renderPanel();
    await seed([item]);

    // Раскрываем строку — подробности не должны повторять заголовок и пояснение.
    const row = container.querySelector(".attention__row-main") as HTMLElement;
    await act(async () => row.click());
    await settle();

    const occurrences = text().split(REQUEST.reason).length - 1;
    expect(occurrences, "формулировка вопроса показана один раз, а не дважды").toBe(1);
    const effect = text().split(REQUEST.effect_summary).length - 1;
    expect(effect, "описание происходящего показано один раз, а не дважды").toBe(1);
  });

  it("раскрытая карточка добавляет только то, чего нет в строке", async () => {
    await act(async () => {
      root.render(<AttentionCard item={item} onDecide={() => undefined} />);
    });
    await settle();
    expect(text()).toContain("Кто спрашивает");
    expect(text()).toContain("reviewer");
    expect(text(), "заголовок вопроса в карточке не повторяется").not.toContain(REQUEST.reason);
    expect(text(), "описание происходящего в карточке не повторяется").not.toContain(REQUEST.effect_summary);
  });

  it("варианты не дублируются: они показаны в строке, а не ещё раз в карточке", async () => {
    await renderPanel();
    await seed([item]);
    const row = container.querySelector(".attention__row-main") as HTMLElement;
    await act(async () => row.click());
    await settle();

    expect(container.querySelector(".attention__card"), "карточка раскрыта").not.toBeNull();
    for (const option of OPTIONS) {
      expect(buttons(option).length, `вариант «${option}» показан один раз`).toBe(1);
    }
  });
});
