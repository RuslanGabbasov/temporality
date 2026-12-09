/**
 * Outline документа (§6.3 плана UX): боковая навигация по структуре — переход
 * к разделу, подсветка текущего при прокрутке, якоря для внутридокументальных
 * ссылок. Поведение (включая сворачивание — эталон веба) — общий OutlineTree
 * @temporality/ui-core; здесь иконка и подписи приложения.
 */

import { type RefObject } from "react";

import { OutlineTree, type OutlineIconProps } from "@temporality/ui-core";
import { useLocale } from "../i18n";

/** Шеврон-иконка (12px, общая для сворачиваемых блоков): поворот задаёт
 *  владелец — OutlineTree (открыт — вниз), сайдбар-списки (открыт — влево). */
export function ChevronIcon({ size = 12, style }: OutlineIconProps) {
  return (
    <svg width={size} height={size} viewBox="0 0 12 12" style={style} aria-hidden="true">
      <path
        d="M4.5 2.5 L8 6 L4.5 9.5"
        fill="none"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function DocumentOutline({ content, rootRef }: {
  content: string;
  rootRef: RefObject<HTMLElement | null>;
}) {
  const { t } = useLocale();
  return (
    <OutlineTree
      content={content}
      rootRef={rootRef}
      title={t("agents.outlineTitle")}
      toggleHint={t("agents.outlineTitle")}
      Icon={ChevronIcon}
    />
  );
}
