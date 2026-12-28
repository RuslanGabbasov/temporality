// @vitest-environment jsdom
import { beforeEach, describe, expect, it } from "vitest";

import type { CheckoutGitState } from "../../api/types";
import {
  detectCheckoutChanges,
  loadCheckoutSnapshot,
  saveCheckoutSnapshot,
  snapshotOf,
} from "./checkoutChanges";

function state(patch: Partial<CheckoutGitState> = {}): CheckoutGitState {
  return {
    path: "/Users/dev/Projects/temporality",
    branch: "main",
    commit: "9f1c2ab",
    detached: false,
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

beforeEach(() => {
  globalThis.localStorage?.clear();
});

describe("обнаружение изменений копии (§6.3)", () => {
  it("ветка сменилась — это видно", () => {
    const changes = detectCheckoutChanges(state({ branch: "feature/x" }), { branch: "main", commit: "9f1c2ab" });
    expect(changes).toEqual([{ kind: "branch_changed", detail: "main → feature/x" }]);
  });

  it("та же ветка, другой коммит — кто-то закоммитил", () => {
    const changes = detectCheckoutChanges(state({ commit: "abc1234" }), { branch: "main", commit: "9f1c2ab" });
    expect(changes).toEqual([{ kind: "new_commits", detail: "9f1c2ab → abc1234" }]);
  });

  it("ничего не изменилось — ничего и не показываем", () => {
    expect(detectCheckoutChanges(state(), { branch: "main", commit: "9f1c2ab" })).toEqual([]);
  });

  it("первый осмотр: сравнивать не с чем, изменений не выдумываем", () => {
    expect(detectCheckoutChanges(state(), undefined)).toEqual([]);
  });

  it("состояние не прочиталось — тоже ничего не выдумываем", () => {
    const broken = state({ error: "не git-репозиторий", branch: undefined, commit: undefined });
    expect(detectCheckoutChanges(broken, { branch: "main" })).toEqual([]);
  });

  it("снимок запоминается по пути копии", () => {
    saveCheckoutSnapshot("/repo", snapshotOf(state()));
    expect(loadCheckoutSnapshot("/repo")).toMatchObject({ branch: "main", commit: "9f1c2ab" });
    expect(loadCheckoutSnapshot("/other")).toBeUndefined();
  });
});
