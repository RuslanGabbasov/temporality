/**
 * Клавиатурная навигация (§18.4): сопоставление хоткеев и перемещение
 * выбора в списках. Чистые функции — тестируются без DOM.
 */

export interface HotkeyEventLike {
  key: string;
  metaKey: boolean;
  ctrlKey: boolean;
  shiftKey: boolean;
  altKey: boolean;
}

export interface HotkeyParts {
  key: string;
  mod: boolean;
  meta: boolean;
  ctrl: boolean;
  shift: boolean;
  alt: boolean;
}

/**
 * Разбор строки вида `mod+k`, `shift+mod+enter`, `escape`.
 * `mod` = Cmd на macOS / Ctrl в остальных ОС (проверяется как meta ИЛИ ctrl).
 */
export function parseHotkey(hotkey: string): HotkeyParts {
  const parts = hotkey.toLowerCase().split("+").filter((p) => p.length > 0);
  const key = parts[parts.length - 1] ?? "";
  const mods = parts.slice(0, -1);
  return {
    key,
    mod: mods.includes("mod"),
    meta: mods.includes("meta") || mods.includes("cmd"),
    ctrl: mods.includes("ctrl") || mods.includes("control"),
    shift: mods.includes("shift"),
    alt: mods.includes("alt") || mods.includes("option"),
  };
}

export function matchHotkey(e: HotkeyEventLike, hotkey: string): boolean {
  const p = parseHotkey(hotkey);
  const key = e.key.toLowerCase();
  if (key !== p.key) return false;
  const modActive = e.metaKey || e.ctrlKey;
  if (p.mod && !modActive) return false;
  if (p.meta && !e.metaKey) return false;
  if (p.ctrl && !e.ctrlKey) return false;
  if (p.shift && !e.shiftKey) return false;
  if (p.alt && !e.altKey) return false;
  // Без явных модификаторов хоткей не срабатывает при зажатом Cmd/Ctrl.
  if (!p.mod && !p.meta && !p.ctrl && (e.metaKey || e.ctrlKey)) return false;
  return true;
}

/** Фокус в поле ввода: глобальные хоткеи не должны перехватывать набор текста. */
export function isEditableTarget(target: unknown): boolean {
  if (target === null || typeof target !== "object") return false;
  const t = target as { tagName?: unknown; isContentEditable?: unknown };
  if (t.isContentEditable === true) return true;
  const tag = typeof t.tagName === "string" ? t.tagName.toLowerCase() : "";
  return tag === "input" || tag === "textarea" || tag === "select";
}

export type NavKey = "up" | "down" | "left" | "right" | "home" | "end";

export function navKeyOf(key: string): NavKey | null {
  switch (key) {
    case "ArrowUp":
      return "up";
    case "ArrowDown":
      return "down";
    case "ArrowLeft":
      return "left";
    case "ArrowRight":
      return "right";
    case "Home":
      return "home";
    case "End":
      return "end";
    default:
      return null;
  }
}

/**
 * Следующий индекс выбора. По умолчанию — прижим к краям,
 * при `wrap` — циклическое перемещение.
 */
export function moveSelection(current: number, count: number, key: NavKey, wrap = false): number {
  if (count <= 0) return 0;
  const clamped = Math.min(Math.max(current, 0), count - 1);
  const delta = key === "up" || key === "left" ? -1 : key === "down" || key === "right" ? 1 : 0;
  if (key === "home") return 0;
  if (key === "end") return count - 1;
  const next = clamped + delta;
  if (next < 0) return wrap ? count - 1 : 0;
  if (next >= count) return wrap ? 0 : count - 1;
  return next;
}
