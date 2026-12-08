/**
 * Черновики композера (§4.6): несохранённый текст и вложения переживают
 * переключение потоков и перезапуск приложения.
 */

import { describe, expect, it } from "vitest";

import {
  DRAFTS_STORAGE_KEY,
  emptyDraft,
  loadDrafts,
  saveDrafts,
  type DraftStorage,
} from "./drafts";

function fakeStorage(initial?: string): DraftStorage & { data: Map<string, string> } {
  const data = new Map<string, string>();
  if (initial !== undefined) data.set(DRAFTS_STORAGE_KEY, initial);
  return {
    data,
    getItem: (key) => data.get(key) ?? null,
    setItem: (key, value) => void data.set(key, value),
    removeItem: (key) => void data.delete(key),
  };
}

describe("drafts", () => {
  it("черновики переживают перезапуск: сохранение и загрузка", () => {
    const storage = fakeStorage();
    saveDrafts(storage, {
      "task-1": { text: "набросок письма", attachments: ["art-1"] },
    });
    const restored = loadDrafts(storage);
    expect(restored["task-1"]).toEqual({ text: "набросок письма", attachments: ["art-1"] });
  });

  it("пустые черновики не копятся в хранилище", () => {
    const storage = fakeStorage();
    saveDrafts(storage, {
      "task-1": { text: "  ", attachments: [] },
      "task-2": emptyDraft(),
    });
    expect(storage.getItem(DRAFTS_STORAGE_KEY)).toBeNull();
  });

  it("битые данные не роняют композер и фильтруются", () => {
    const storage = fakeStorage(`{"task-1":{"text":42,"attachments":"x"},"task-2":null}`);
    const restored = loadDrafts(storage);
    expect(restored["task-1"]).toEqual({ text: "", attachments: [] });
    expect(restored["task-2"]).toBeUndefined();

    const broken = fakeStorage("{не json");
    expect(loadDrafts(broken)).toEqual({});
  });
});
