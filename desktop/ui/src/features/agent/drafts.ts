/**
 * Черновики композера (§4.6 плана UX, C-07): несохранённый текст и вложения
 * переживают переключение потоков и перезапуск приложения. Чистые функции —
 * покрыты vitest; хранилище подставляется снаружи (localStorage в UI).
 *
 * Вложения (A-02..A-06): у каждого файла своё состояние жизненного цикла
 * «локальный файл → загрузка → принят сервером» (§4.5); ошибка загрузки
 * локальна для файла и не роняет остальные.
 */

export type DraftAttachmentStatus = "uploading" | "ready" | "error";

export interface DraftAttachment {
  /** Локальный id записи (для файла до загрузки — стабильный локальный ключ). */
  id: string;
  /** Имя файла — показывается в списке до отправки (A-03). */
  name: string;
  size?: number;
  mime?: string;
  status: DraftAttachmentStatus;
  /** id вложения на сервере — появляется только после подтверждения (§4.5). */
  artifact_id?: string;
  /** Причина ошибки загрузки файла (A-06). */
  error?: string;
}

export interface ComposerDraft {
  text: string;
  attachments: DraftAttachment[];
}

export interface DraftStorage {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem(key: string): void;
}

export const DRAFTS_STORAGE_KEY = "temporality.desktop.composer-drafts";

export function emptyDraft(): ComposerDraft {
  return { text: "", attachments: [] };
}

/** localStorage приложения; в окружениях без него — тихое хранилище в памяти. */
export function getDraftStorage(): DraftStorage {
  try {
    if (typeof globalThis.localStorage !== "undefined") return globalThis.localStorage;
  } catch {
    // приватный режим браузера может бросать при доступе
  }
  const memory = new Map<string, string>();
  return {
    getItem: (key) => memory.get(key) ?? null,
    setItem: (key, value) => void memory.set(key, value),
    removeItem: (key) => void memory.delete(key),
  };
}

/** Черновики всех потоков из хранилища: битые данные не роняют композер. */
export function loadDrafts(storage: DraftStorage): Record<string, ComposerDraft> {
  const raw = storage.getItem(DRAFTS_STORAGE_KEY);
  if (raw === null) return {};
  try {
    const parsed = JSON.parse(raw) as Record<string, unknown>;
    const out: Record<string, ComposerDraft> = {};
    for (const [key, value] of Object.entries(parsed)) {
      if (value === null || typeof value !== "object") continue;
      const entry = value as Partial<ComposerDraft> & { attachments?: unknown };
      out[key] = {
        text: typeof entry.text === "string" ? entry.text : "",
        attachments: normalizeStoredAttachments(entry.attachments),
      };
    }
    return out;
  } catch {
    return {};
  }
}

/**
 * Вложения из хранилища: только принятые сервером (§4.5 — «отправлено»
 * означает подтверждение). Старый формат (массив id) читается как список
 * готовых вложений. Незавершённые загрузки не переживают перезапуск —
 * файл нужно выбрать заново.
 */
export function normalizeStoredAttachments(raw: unknown): DraftAttachment[] {
  if (!Array.isArray(raw)) return [];
  const out: DraftAttachment[] = [];
  for (const item of raw) {
    if (typeof item === "string") {
      out.push({ id: item, name: item, status: "ready", artifact_id: item });
      continue;
    }
    if (item === null || typeof item !== "object") continue;
    const entry = item as Partial<DraftAttachment>;
    if (typeof entry.id !== "string") continue;
    if (entry.status !== "ready" || typeof entry.artifact_id !== "string") continue;
    out.push({
      id: entry.id,
      name: typeof entry.name === "string" ? entry.name : entry.artifact_id,
      size: typeof entry.size === "number" ? entry.size : undefined,
      mime: typeof entry.mime === "string" ? entry.mime : undefined,
      status: "ready",
      artifact_id: entry.artifact_id,
    });
  }
  return out;
}

/**
 * Сохраняет черновики: вложения пишутся только после подтверждения сервером,
 * пустые записи вычищаются, чтобы не копить мусор.
 */
export function saveDrafts(storage: DraftStorage, drafts: Record<string, ComposerDraft>): void {
  const out: Record<string, ComposerDraft> = {};
  for (const [key, draft] of Object.entries(drafts)) {
    const attachments = draft.attachments.filter(
      (item) => item.status === "ready" && item.artifact_id !== undefined,
    );
    if (draft.text.trim() === "" && attachments.length === 0) continue;
    out[key] = {
      text: draft.text,
      attachments: attachments.map((item) => ({
        id: item.id,
        name: item.name,
        size: item.size,
        mime: item.mime,
        status: "ready" as const,
        artifact_id: item.artifact_id,
      })),
    };
  }
  if (Object.keys(out).length === 0) {
    storage.removeItem(DRAFTS_STORAGE_KEY);
    return;
  }
  storage.setItem(DRAFTS_STORAGE_KEY, JSON.stringify(out));
}

/** id принятых сервером вложений — состав отправляемого сообщения (A-08). */
export function readyArtifactIds(draft: ComposerDraft): string[] {
  return draft.attachments
    .filter((item) => item.status === "ready" && item.artifact_id !== undefined)
    .map((item) => item.artifact_id!);
}

/** Есть ли вложения, ещё не готовые к отправке (загрузка/ошибка). */
export function hasPendingAttachments(draft: ComposerDraft): boolean {
  return draft.attachments.some((item) => item.status !== "ready");
}

/** Обновить запись вложения по локальному id (A-04/A-06: удаление, повтор). */
export function patchAttachment(
  draft: ComposerDraft,
  id: string,
  patch: Partial<DraftAttachment>,
): ComposerDraft {
  return {
    ...draft,
    attachments: draft.attachments.map((item) => (item.id === id ? { ...item, ...patch } : item)),
  };
}

/** Удалить вложение до отправки (A-04) — по локальному id. */
export function removeAttachment(draft: ComposerDraft, id: string): ComposerDraft {
  return { ...draft, attachments: draft.attachments.filter((item) => item.id !== id) };
}

/**
 * Текст для отправки с учётом вложений: готовые вложения отмечаются строками
 * вложения (web-конвенция `[Attached file: …]`), файлы в загрузке не
 * отправляются — они явно видны в списке до отправки.
 */
export function composeAttachmentNote(attachments: readonly DraftAttachment[]): string {
  const ready = attachments.filter((item) => item.status === "ready");
  if (ready.length === 0) return "";
  return ready.map((item) => `[Attached file: ${item.name}]`).join("\n");
}

// --- Черновики по диалогу: короткие обёртки для рабочего места -------------
//
// Хранилище в проекте объектное (composer + вложения), а рабочему месту нужен
// только текст: эти две функции прячут разницу, не заводя второго хранилища.

export function loadDraft(dialogId: string): string {
  const drafts = loadDrafts(getDraftStorage());
  return drafts[dialogId]?.text ?? "";
}

export function saveDraft(dialogId: string, text: string): void {
  const storage = getDraftStorage();
  const drafts = loadDrafts(storage);
  drafts[dialogId] = { text, attachments: drafts[dialogId]?.attachments ?? [] };
  saveDrafts(storage, drafts);
}
