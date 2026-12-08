/**
 * Черновики композера (§4.6 плана UX): несохранённый текст и вложения
 * переживают переключение потоков и перезапуск приложения. Чистые функции —
 * покрыты vitest; хранилище подставляется снаружи (localStorage в UI).
 */

export interface ComposerDraft {
  text: string;
  attachments: string[];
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
      const entry = value as Partial<ComposerDraft>;
      out[key] = {
        text: typeof entry.text === "string" ? entry.text : "",
        attachments: Array.isArray(entry.attachments)
          ? entry.attachments.filter((id): id is string => typeof id === "string")
          : [],
      };
    }
    return out;
  } catch {
    return {};
  }
}

/** Сохраняет черновики; пустые записи вычищаются, чтобы не копить мусор. */
export function saveDrafts(storage: DraftStorage, drafts: Record<string, ComposerDraft>): void {
  const out: Record<string, ComposerDraft> = {};
  for (const [key, draft] of Object.entries(drafts)) {
    if (draft.text.trim() === "" && draft.attachments.length === 0) continue;
    out[key] = { text: draft.text, attachments: [...draft.attachments] };
  }
  if (Object.keys(out).length === 0) {
    storage.removeItem(DRAFTS_STORAGE_KEY);
    return;
  }
  storage.setItem(DRAFTS_STORAGE_KEY, JSON.stringify(out));
}
