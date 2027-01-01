/**
 * Иконки интерфейса — настоящий SVG, а не эмоджи и не символы шрифта.
 *
 * Эмоджи и типографские значки (✕, ⚙, 🗑, ✳…) рисовались шрифтом системы:
 * на разных машинах это разные картинки, разной величины и разного цвета, а в
 * тёмной теме часть из них оставалась цветной и выбивалась из интерфейса.
 * Здесь один набор: сетка 24×24, обводка 1.5, скруглённые концы, цвет — из
 * currentColor, поэтому иконка сама красится в цвет текста и одинаково
 * выглядит в светлой и тёмной теме.
 */

import type { CSSProperties, ReactElement } from "react";

export type IconName =
  | "close"
  | "plus"
  | "settings"
  | "chevronDown"
  | "chevronUp"
  | "chevronRight"
  | "check"
  | "trash"
  | "monitor"
  | "openWindow"
  | "sparkle"
  | "pencil"
  | "send"
  | "file";

/**
 * Контуры иконок. Все нарисованы на сетке 24×24 и обводкой, а не заливкой:
 * так они остаются лёгкими и читаются в мелком размере.
 */
const PATHS: Record<IconName, ReactElement> = {
  close: <path d="M6.5 6.5l11 11M17.5 6.5l-11 11" />,
  plus: <path d="M12 5.5v13M5.5 12h13" />,
  settings: (
    <>
      <circle cx="12" cy="12" r="3.1" />
      <path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 0 1 0 2.83 2 2 0 0 1-2.83 0l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-2 2 2 2 0 0 1-2-2v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 0 1-2.83 0 2 2 0 0 1 0-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1-2-2 2 2 0 0 1 2-2h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 0 1 0-2.83 2 2 0 0 1 2.83 0l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 2-2 2 2 0 0 1 2 2v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 0 1 2.83 0 2 2 0 0 1 0 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 2 2 2 2 0 0 1-2 2h-.09a1.65 1.65 0 0 0-1.51 1z" />
    </>
  ),
  chevronDown: <path d="M6.5 9.5l5.5 5.5 5.5-5.5" />,
  chevronUp: <path d="M6.5 14.5l5.5-5.5 5.5 5.5" />,
  chevronRight: <path d="M9.5 6.5l5.5 5.5-5.5 5.5" />,
  check: <path d="M5 12.5l4.5 4.5L19 7.5" />,
  trash: (
    <>
      <path d="M4.5 7h15" />
      <path d="M9.5 7V4.8h5V7" />
      <path d="M6.8 7l.9 12.4h8.6L17.2 7" />
      <path d="M10.2 10.4v5.8M13.8 10.4v5.8" />
    </>
  ),
  monitor: (
    <>
      <rect x="3.2" y="5" width="17.6" height="11.2" rx="1.8" />
      <path d="M8.2 20h7.6M12 16.2V20" />
    </>
  ),
  // «Открыть в новом окне»: окно со знаком нового содержимого внутри.
  openWindow: (
    <>
      <rect x="3.5" y="5.5" width="17" height="13" rx="1.8" />
      <path d="M12 9.5v5M9.5 12h5" />
    </>
  ),
  sparkle: <path d="M12 3.6c.6 4.3 1.8 5.5 6.1 6.1-4.3.6-5.5 1.8-6.1 6.1-.6-4.3-1.8-5.5-6.1-6.1 4.3-.6 5.5-1.8 6.1-6.1z" />,
  pencil: (
    <>
      <path d="M4.5 19.5h3.8L18.6 9.2l-3.8-3.8L4.5 15.7z" />
      <path d="M14.8 5.4l3.8 3.8" />
    </>
  ),
  send: <path d="M12 19V5.2M5.8 11.4L12 5.2l6.2 6.2" />,
  file: (
    <>
      <path d="M6.2 3.6h7.4L18 8v12.4H6.2z" />
      <path d="M13.6 3.6V8H18" />
    </>
  ),
};

export interface IconProps {
  name: IconName;
  /** Размер в пикселях; по умолчанию 16 — как у текста вокруг. */
  size?: number;
  className?: string;
  style?: CSSProperties;
  /**
   * Подпись для тех, кто не видит иконку. Без неё иконка считается
   * украшением и прячется от скринридера — подпись обычно несёт кнопка.
   */
  title?: string;
}

export function Icon({ name, size = 16, className, style, title }: IconProps) {
  return (
    <svg
      className={className === undefined ? "icon" : `icon ${className}`}
      style={style}
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={1.6}
      strokeLinecap="round"
      strokeLinejoin="round"
      role={title === undefined ? undefined : "img"}
      aria-hidden={title === undefined ? true : undefined}
      aria-label={title}
      focusable="false"
    >
      {title !== undefined && <title>{title}</title>}
      {PATHS[name]}
    </svg>
  );
}

/** Имена всех иконок — для тестов и для проверки полноты набора. */
export const ICON_NAMES = Object.keys(PATHS) as IconName[];
