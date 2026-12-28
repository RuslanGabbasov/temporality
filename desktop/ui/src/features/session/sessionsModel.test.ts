// @vitest-environment jsdom
import { beforeEach, describe, expect, it } from "vitest";

import type { WorkSession } from "../../api/types";
import {
  activityTime,
  dialogIdsOf,
  linksOfKind,
  loadPersonalState,
  loadPinnedSessionIds,
  pendingRefsFromItems,
  savePersonalState,
  searchSessions,
  sessionCardView,
  sessionNeedsHuman,
  splitSessions,
  suggestSessionTitle,
  taskIdsOf,
  togglePinnedSession,
  validateSessionDraft,
} from "./sessionsModel";

function session(patch: Partial<WorkSession> = {}): WorkSession {
  return {
    id: "wsess-1",
    title: "Переработка синхронизации",
    description: "разбираем очередь изменений",
    created_at: "2026-12-20T10:00:00Z",
    updated_at: "2026-12-21T10:00:00Z",
    last_activity_at: "2026-12-22T10:00:00Z",
    ...patch,
  };
}

beforeEach(() => {
  globalThis.localStorage?.clear();
});

describe("карточка сессии (§3.1)", () => {
  it("показывает предмет работы, контекст и резюме изменения", () => {
    const view = sessionCardView(
      session({ last_change_summary: "агент подготовил реализацию, ожидает проверки" }),
      { projectName: "Omni", sagaTitle: "Синхронизация" },
    );
    expect(view.title).toBe("Переработка синхронизации");
    expect(view.description).toBe("разбираем очередь изменений");
    expect(view.context).toBe("Omni · Синхронизация");
    expect(view.lastChange).toBe("агент подготовил реализацию, ожидает проверки");
    expect(view.needsHuman).toBe(false);
    expect(view.lastActivity).toBe("2026-12-22T10:00:00Z");
  });

  it("обходится без контекста и резюме, когда их нет", () => {
    const view = sessionCardView(session({ description: "   ", last_change_summary: "" }));
    expect(view.description).toBeUndefined();
    expect(view.context).toBeUndefined();
    expect(view.lastChange).toBeUndefined();
  });

  it("пустое название не оставляет карточку без подписи", () => {
    expect(sessionCardView(session({ title: "  " })).title).toBe("wsess-1");
  });
});

describe("список сессий", () => {
  it("закреплённые выше недавних, внутри — по последней активности", () => {
    const sessions = [
      session({ id: "a", title: "Старая", last_activity_at: "2026-12-01T10:00:00Z" }),
      session({ id: "b", title: "Свежая", last_activity_at: "2026-12-23T10:00:00Z" }),
      session({ id: "c", title: "Закреплённая", last_activity_at: "2026-11-01T10:00:00Z" }),
    ];
    const split = splitSessions(sessions, ["c"], false);
    expect(split.pinned.map((s) => s.id)).toEqual(["c"]);
    expect(split.recent.map((s) => s.id)).toEqual(["b", "a"]);
  });

  it("архивные не смешиваются с активными", () => {
    const sessions = [
      session({ id: "active" }),
      session({ id: "old", archived_at: "2026-12-20T00:00:00Z" }),
    ];
    expect(splitSessions(sessions, [], false).recent.map((s) => s.id)).toEqual(["active"]);
    expect(splitSessions(sessions, [], true).recent.map((s) => s.id)).toEqual(["old"]);
  });

  it("активность берётся из последнего известного времени", () => {
    expect(activityTime(session())).toBeGreaterThan(0);
    expect(activityTime(session({ last_activity_at: undefined, updated_at: undefined, created_at: "2026-12-20T10:00:00Z" })))
      .toBe(Date.parse("2026-12-20T10:00:00Z"));
  });

  it("поиск по названию и предмету работы", () => {
    const sessions = [session(), session({ id: "wsess-2", title: "Дефект сборки", description: "падает линтер" })];
    expect(searchSessions(sessions, "линтер").map((s) => s.id)).toEqual(["wsess-2"]);
    expect(searchSessions(sessions, "СИНХРОНИЗАЦИИ").map((s) => s.id)).toEqual(["wsess-1"]);
    expect(searchSessions(sessions, "  ")).toHaveLength(2);
  });
});

describe("содержимое сессии (§2.1)", () => {
  it("диалоги и work items берутся по виду связи", () => {
    const rich = session({
      links: [
        { session_id: "wsess-1", kind: "dialog", ref_id: "at-1", added_at: "2026-12-20T10:00:00Z" },
        { session_id: "wsess-1", kind: "dialog", ref_id: "at-2", added_at: "2026-12-20T10:01:00Z" },
        { session_id: "wsess-1", kind: "task", ref_id: "task-9", added_at: "2026-12-20T10:02:00Z" },
      ],
    });
    expect(dialogIdsOf(rich)).toEqual(["at-1", "at-2"]);
    expect(taskIdsOf(rich)).toEqual(["task-9"]);
    expect(linksOfKind(rich, "run")).toEqual([]);
  });

  it("участие человека требуется, если запрос ждёт по диалогу или запуску сессии", () => {
    const rich = session({
      links: [
        { session_id: "wsess-1", kind: "dialog", ref_id: "at-1", added_at: "2026-12-20T10:00:00Z" },
        { session_id: "wsess-1", kind: "run", ref_id: "run-7", added_at: "2026-12-20T10:00:00Z" },
      ],
    });
    expect(sessionNeedsHuman(rich, { dialogIds: ["at-1"] })).toBe(true);
    expect(sessionNeedsHuman(rich, { runIds: ["run-7"] })).toBe(true);
    expect(sessionNeedsHuman(rich, { dialogIds: ["at-999"] })).toBe(false);
    expect(sessionNeedsHuman(rich)).toBe(false);
  });

  it("участие требуется и по прямому session_id запроса (§5.2)", () => {
    // Раньше учитывались только диалоги и запуски, поэтому запрос, который
    // ядро уже привязало к сессии, карточку не помечал.
    expect(sessionNeedsHuman(session(), { sessionIds: ["wsess-1"] })).toBe(true);
    expect(sessionNeedsHuman(session(), { sessionIds: ["wsess-2"] })).toBe(false);
  });
});

describe("ссылки из очереди центра активности (§3.1, §3.2)", () => {
  it("собирает сессии, диалоги и запуски из нерешённых запросов", () => {
    const refs = pendingRefsFromItems([
      {
        resolved: false,
        request: { session_id: "wsess-1", run_id: "run-7", task_id: "at-1" },
      },
      { resolved: false, request: { session_id: "wsess-2" } },
    ]);
    expect(refs.sessionIds).toEqual(["wsess-1", "wsess-2"]);
    expect(refs.runIds).toEqual(["run-7"]);
    expect(refs.dialogIds).toEqual(["at-1"]);
  });

  it("решённые запросы и запросы без сессии не помечают карточки", () => {
    const refs = pendingRefsFromItems([
      { resolved: true, request: { session_id: "wsess-done" } },
      { resolved: false, request: {} },
      { resolved: false },
    ]);
    expect(refs.sessionIds).toEqual([]);
    expect(refs.dialogIds).toEqual([]);
    expect(refs.runIds).toEqual([]);
    expect(sessionNeedsHuman(session(), refs)).toBe(false);
  });
});

describe("форма создания", () => {
  it("название обязательно", () => {
    expect(validateSessionDraft({ title: "   " })).toEqual({ ok: false, messageKey: "sessions.create.titleRequired" });
    expect(validateSessionDraft({ title: "Новая сессия" }).ok).toBe(true);
  });
});

describe("персональное рабочее место (§2.2, §9.4)", () => {
  it("выбранный диалог и вид переживают возврат в сессию", () => {
    savePersonalState("wsess-1", { dialogId: "at-2", view: "dialog" });
    savePersonalState("wsess-2", { dialogId: "at-9" });
    expect(loadPersonalState("wsess-1")).toEqual({ dialogId: "at-2", view: "dialog" });
    expect(loadPersonalState("wsess-2")).toEqual({ dialogId: "at-9" });
    expect(loadPersonalState("wsess-3")).toEqual({});
  });

  it("закрепление — личный выбор и не трогает другие сессии", () => {
    expect(loadPinnedSessionIds()).toEqual([]);
    expect(togglePinnedSession("wsess-1")).toEqual(["wsess-1"]);
    expect(togglePinnedSession("wsess-2")).toEqual(["wsess-1", "wsess-2"]);
    expect(togglePinnedSession("wsess-1")).toEqual(["wsess-2"]);
  });
});

// Название сессии не спрашивают у человека — его подбирают из того, чем он
// занят. Требование продукта: «он просто начинает работу и это сразу создает
// сессию предлагая подбирая к ней какое-то подходящее название».
describe("подбор названия сессии", () => {
  const now = new Date("2026-12-27T10:00:00Z");

  it("явное название человека важнее любого контекста", () => {
    expect(
      suggestSessionTitle({ explicit: "Починить очередь синхронизации", firstText: "что угодно", folder: "/tmp/x", now }),
    ).toBe("Починить очередь синхронизации");
  });

  it("название выводится из первого запроса — человек просто начал работу", () => {
    expect(suggestSessionTitle({ firstText: "Подбери кандидата на владельца продукта", now })).toBe(
      "Подбери кандидата на владельца продукта",
    );
  });

  it("длинный запрос обрезается по границе слова, а не посреди него", () => {
    const long = "Нужно разобраться с очередью синхронизации и повторами отправки, а ещё с конфликтами версий";
    const title = suggestSessionTitle({ firstText: long, now });
    expect(title.length).toBeLessThanOrEqual(61);
    expect(title.endsWith("…")).toBe(true);
    expect(title).not.toMatch(/\s…$/);
  });

  it("рабочая папка с инициализированным git даёт имя по последнему сегменту", () => {
    expect(suggestSessionTitle({ folder: "~/Projects/hh/.git", now })).toBe("hh");
    expect(suggestSessionTitle({ folder: "/Users/ruslan/Projects/temporality", now })).toBe("temporality");
  });

  it("проект, затем агент, затем дата — каждый следующий фолбэк", () => {
    expect(suggestSessionTitle({ projectName: "Reporting", now })).toBe("Reporting");
    expect(suggestSessionTitle({ agentName: "Delivery Operations", now })).toBe("Delivery Operations");
    expect(suggestSessionTitle({ now })).toBe("Сессия 27.12");
  });

  it("никогда не возвращает пустое имя — сессия не создаётся безымянной", () => {
    expect(suggestSessionTitle({})).not.toBe("");
    expect(suggestSessionTitle({ explicit: "   ", firstText: "\n\n", folder: "/", now })).toBe("Сессия 27.12");
  });
});
