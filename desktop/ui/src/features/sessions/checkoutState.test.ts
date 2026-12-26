import { describe, expect, it } from "vitest";

import type { CheckoutGitState } from "../../api/types";
import { checkoutAdvice, checkoutStateView, checkoutsNeedingAttention } from "./checkoutState";

function state(patch: Partial<CheckoutGitState> = {}): CheckoutGitState {
  return {
    path: "/Users/dev/Projects/temporality",
    branch: "main",
    commit: "9f1c2ab",
    detached: false,
    upstream: "origin/main",
    ahead: 0,
    behind: 0,
    upstream_gone: false,
    no_commits: false,
    staged: [],
    unstaged: [],
    untracked: [],
    conflicted: [],
    changed_count: 0,
    clean: true,
    ...patch,
  } as CheckoutGitState;
}

describe("безопасный следующий шаг (§4.2)", () => {
  it("чистая копия, которая не отстала — делать нечего", () => {
    expect(checkoutAdvice(state()).key).toBe("git.advice.clean");
  });

  it("отстали, но есть незакоммиченная работа — НЕ обновляем", () => {
    const dirtyBehind = state({ behind: 3, unstaged: ["src/a.rs"], changed_count: 1, clean: false });
    expect(checkoutAdvice(dirtyBehind).key).toBe("git.advice.behindDirty");
  });

  it("отстали и чисто — обновление безопасно, но его делает человек", () => {
    expect(checkoutAdvice(state({ behind: 3 })).key).toBe("git.advice.behindClean");
  });

  it("конфликты важнее всего остального", () => {
    const conflicted = state({ conflicted: ["a.rs"], behind: 2, clean: false, changed_count: 1 });
    expect(checkoutAdvice(conflicted).key).toBe("git.advice.conflicts");
  });

  it("нечем обновляться: нет коммитов, удалённая ветка исчезла, отсоединённый HEAD", () => {
    expect(checkoutAdvice(state({ no_commits: true, commit: undefined })).key).toBe("git.advice.noCommits");
    expect(checkoutAdvice(state({ upstream_gone: true })).key).toBe("git.advice.upstreamGone");
    expect(checkoutAdvice(state({ detached: true, branch: undefined })).key).toBe("git.advice.detached");
  });

  it("впереди удалённой ветки и просто грязная копия — разные советы", () => {
    expect(checkoutAdvice(state({ ahead: 2 })).key).toBe("git.advice.ahead");
    expect(checkoutAdvice(state({ unstaged: ["a.rs"], changed_count: 1, clean: false })).key).toBe("git.advice.dirty");
  });

  it("состояние не прочиталось — так и говорим, ничего не выдумывая", () => {
    const broken = state({ error: "git недоступен: No such file or directory", branch: undefined, commit: undefined });
    expect(checkoutAdvice(broken).key).toBe("git.advice.unavailable");
    expect(checkoutStateView(broken).problem).toContain("git недоступен");
  });
});

describe("представление состояния копии", () => {
  it("собирает короткую строку: ветка, коммит, число изменений", () => {
    expect(checkoutStateView(state()).summary).toBe("main · 9f1c2ab");
    expect(checkoutStateView(state({ unstaged: ["a.rs", "b.rs"], changed_count: 2, clean: false })).summary).toBe("main · 9f1c2ab · ±2");
  });

  it("требует внимания при конфликтах и отставании", () => {
    expect(checkoutStateView(state()).needsAttention).toBe(false);
    expect(checkoutStateView(state({ behind: 1 })).needsAttention).toBe(true);
    expect(checkoutStateView(state({ conflicted: ["a.rs"], clean: false, changed_count: 1 })).needsAttention).toBe(true);
  });

  it("считает копии, которые требуют внимания", () => {
    const states = [state(), state({ behind: 2 }), state({ error: "не git-репозиторий" })];
    expect(checkoutsNeedingAttention(states)).toHaveLength(2);
  });
});
