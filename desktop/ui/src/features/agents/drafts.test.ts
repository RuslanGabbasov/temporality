/**
 * Черновики композера (§4.6, C-07): несохранённый текст и вложения переживают
 * переключение потоков и перезапуск приложения. Вложения (A-02..A-06): жизненный
 * цикл «локальный файл → загрузка → принят сервером», ошибка локальна для файла.
 */

import { describe, expect, it } from "vitest";

import {
  DRAFTS_STORAGE_KEY,
  composeAttachmentNote,
  emptyDraft,
  hasPendingAttachments,
  loadDrafts,
  normalizeStoredAttachments,
  patchAttachment,
  readyArtifactIds,
  removeAttachment,
  saveDrafts,
  type DraftAttachment,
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

const ready = (name: string, artifactId: string): DraftAttachment => ({
  id: `file-${name}`,
  name,
  status: "ready",
  artifact_id: artifactId,
});

describe("drafts", () => {
  it("черновики переживают перезапуск: сохранение и загрузка", () => {
    const storage = fakeStorage();
    saveDrafts(storage, {
      "task-1": { text: "набросок письма", attachments: [ready("art-1", "art-1")] },
    });
    const restored = loadDrafts(storage);
    expect(restored["task-1"]).toEqual({
      text: "набросок письма",
      attachments: [ready("art-1", "art-1")],
    });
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

  it("старый формат вложений (массив id) читается как готовые", () => {
    expect(normalizeStoredAttachments(["art-9", 42, null])).toEqual([
      { id: "art-9", name: "art-9", status: "ready", artifact_id: "art-9" },
    ]);
  });
});

describe("жизненный цикл вложений (A-02..A-06)", () => {
  const uploading: DraftAttachment = {
    id: "f1",
    name: "diagram.png",
    size: 1024,
    mime: "image/png",
    status: "uploading",
  };

  it("файл в загрузке не считается отправленным (§4.5)", () => {
    const draft = { text: "x", attachments: [uploading] };
    expect(readyArtifactIds(draft)).toEqual([]);
    expect(hasPendingAttachments(draft)).toBe(true);
  });

  it("принятый сервером файл попадает в состав отправки", () => {
    const draft = {
      text: "x",
      attachments: [uploading, ready("note.md", "art-2")],
    };
    expect(readyArtifactIds(draft)).toEqual(["art-2"]);
    expect(hasPendingAttachments(draft)).toBe(true);
  });

  it("ошибка загрузки локальна для файла и не теряет его запись (A-06)", () => {
    const failed = patchAttachment(
      { text: "x", attachments: [uploading, ready("b.md", "art-2")] },
      "f1",
      { status: "error", error: "network down" },
    );
    expect(failed.attachments[0]).toEqual({ ...uploading, status: "error", error: "network down" });
    expect(failed.attachments[1]?.status).toBe("ready");
    expect(readyArtifactIds(failed)).toEqual(["art-2"]);
    // Повтор загрузки — та же запись в состоянии загрузки.
    const retry = patchAttachment(failed, "f1", { status: "uploading", error: undefined });
    expect(retry.attachments[0]?.status).toBe("uploading");
  });

  it("вложение удаляется до отправки по своему id (A-04)", () => {
    const draft = removeAttachment(
      { text: "x", attachments: [uploading, ready("b.md", "art-2")] },
      "f1",
    );
    expect(draft.attachments.map((item) => item.id)).toEqual(["file-b.md"]);
  });

  it("в незавершённом состоянии вложения не сохраняются на диск", () => {
    const storage = fakeStorage();
    saveDrafts(storage, {
      "task-1": { text: "текст", attachments: [uploading] },
    });
    expect(loadDrafts(storage)["task-1"]).toEqual({ text: "текст", attachments: [] });
  });

  it("текст отправки отмечает только готовые файлы (web-конвенция)", () => {
    expect(composeAttachmentNote([uploading, ready("a.md", "art-1")])).toBe(
      "[Attached file: a.md]",
    );
    expect(composeAttachmentNote([uploading])).toBe("");
  });
});
