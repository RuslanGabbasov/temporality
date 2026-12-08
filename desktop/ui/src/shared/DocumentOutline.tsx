/**
 * Outline документа (§6.3 плана UX): боковая навигация по структуре — переход
 * к разделу, подсветка текущего при прокрутке, якоря для внутридокументальных
 * ссылок. Построение структуры — общая логика ui-core (эталон —
 * DocumentOutline веба); здесь визуализация на дизайн-токенах приложения.
 */

import { useEffect, useMemo, useState, type RefObject } from "react";

import { parseOutline, resolveHeadingEls } from "@temporality/ui-core";
import { cx } from "../design";
import { useLocale } from "../i18n";

/** Смещение «достигнутого» раздела: заголовок под верхней кромкой окна. */
const REACH_OFFSET = 130;

export function DocumentOutline({ content, rootRef }: {
  content: string;
  rootRef: RefObject<HTMLElement | null>;
}) {
  const { t } = useLocale();
  const outline = useMemo(() => parseOutline(content), [content]);
  const [activeId, setActiveId] = useState("");
  const [open, setOpen] = useState(true);

  // Якоря для внутридокументальных ссылок («См. [Установка](#setup)») —
  // стабильные slug'и outline проставляются на заголовки, как в вебе.
  useEffect(() => {
    const root = rootRef.current;
    if (!root || outline.length === 0) return;
    const els = resolveHeadingEls(root, outline);
    els.forEach((el, i) => {
      const item = outline[i];
      if (el && item && el.id !== item.id) el.id = item.id;
    });
  }, [outline, rootRef]);

  // Подсветка текущего раздела: последний заголовок над верхней кромкой.
  // scroll ловится в capture-фазе: прокручиваются контейнеры приложения
  // (модалка, просмотрщик), а не окно — их события не всплывают.
  useEffect(() => {
    if (outline.length < 2) return;
    const root = rootRef.current;
    if (!root) return;
    let frame = 0;
    const update = () => {
      frame = 0;
      const els = resolveHeadingEls(root, outline);
      let current = "";
      for (let i = 0; i < els.length; i++) {
        const el = els[i];
        if (!el) continue;
        if (el.getBoundingClientRect().top <= REACH_OFFSET) current = outline[i]!.id;
      }
      setActiveId(current || (outline.find((_, i) => els[i])?.id ?? ""));
    };
    const schedule = () => {
      if (!frame) frame = requestAnimationFrame(update);
    };
    update();
    window.addEventListener("scroll", schedule, { passive: true, capture: true });
    window.addEventListener("resize", schedule);
    return () => {
      window.removeEventListener("scroll", schedule, { capture: true });
      window.removeEventListener("resize", schedule);
      if (frame) cancelAnimationFrame(frame);
    };
  }, [outline, rootRef]);

  // Меньше двух заголовков — прыгать не по чему.
  if (outline.length < 2) return null;

  const jumpTo = (index: number) => {
    const root = rootRef.current;
    if (!root) return;
    const el = resolveHeadingEls(root, outline)[index];
    if (!el) return;
    setActiveId(outline[index]!.id);
    const rect = el.getBoundingClientRect();
    // jsdom без вёрстки отдаёт нулевой rect — прокрутка бессмысленна.
    if (rect.top === 0 && rect.bottom === 0) return;
    el.scrollIntoView({ behavior: "smooth", block: "start" });
  };

  const minLevel = Math.min(...outline.map((item) => item.level));

  return (
    <nav
      className={cx("doc-outline", !open && "doc-outline--collapsed")}
      aria-label={t("agents.outlineTitle")}
    >
      <button
        type="button"
        className="doc-outline__title"
        onClick={() => setOpen((value) => !value)}
        title={t("agents.outlineTitle")}
      >
        {open ? t("agents.outlineTitle") : "›"}
      </button>
      {open &&
        outline.map((item, index) => (
          <button
            key={`${item.id}:${index}`}
            type="button"
            className={cx("doc-outline__item", activeId === item.id && "doc-outline__item--active")}
            style={{ paddingLeft: `${0.3 + (item.level - minLevel) * 0.65}rem` }}
            title={item.text}
            onClick={() => jumpTo(index)}
          >
            {item.text}
          </button>
        ))}
    </nav>
  );
}
