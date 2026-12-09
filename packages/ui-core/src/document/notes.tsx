/**
 * Отображение замечаний к фрагментам (эталон — Artifacts.tsx веба): попап
 * активного замечания у фрагмента (цитата/замена/комментарий) и список
 * замечаний (рейл-индекс). «Кожа» форм редактирования и кнопки действий
 * инжектируются платформой (children/renderActions) — здесь общая логика
 * позиционирования, якорей и разметка `artifact-note-popover*` /
 * `artifact-review-*`.
 */

import { Fragment, useEffect, useRef, useState, type MouseEvent as ReactMouseEvent, type ReactNode, type RefObject } from "react";
import {
  ANNOTATION_KINDS,
  annotationKindPriority,
  findAnnotationMark,
  type AnnotationKind,
  type AnnotationRecord,
} from "./annotations";
import type { FragmentNoteDraft, FragmentNoteMenu } from "./noteMenu";

// ── активное замечание: якорь, клики по меткам, внешний клик ──────────────

export interface AnnotationPopoverAnchor {
  left: number;
  top: number;
  placement: "below" | "above";
}

/**
 * Поведение активного замечания поверх тела: клик по метке переключает
 * активное (повторный клик закрывает), клик вне метки и попапа снимает
 * выбор, попап держится за метку при прокрутке/ресайзе (position: fixed —
 * документ-координаты съехали бы от каждого позиционированного предка).
 */
export function useAnnotationNoteAnchor<T>({ rootRef, activeId, activeItem, contentKey, onActiveChange, onDismiss, popupSelector = ".artifact-note-popover" }: {
  rootRef: RefObject<HTMLElement | null>;
  /** Активное замечание ('' — нет). */
  activeId: string;
  /** Запись активного замечания (undefined — id не в текущей версии). */
  activeItem: T | undefined;
  /** Тело документа: триггер перепривязки попапа после перерисовки. */
  contentKey: string;
  /** Клик по метке: новый активный id ('' — снять выбор). */
  onActiveChange: (nextId: string) => void;
  /** Клик вне метки и попапа. */
  onDismiss: () => void;
  /** Попап платформы, клик по которому — не «вне». */
  popupSelector?: string;
}): { anchor: AnnotationPopoverAnchor | null } {
  const [anchor, setAnchor] = useState<AnnotationPopoverAnchor | null>(null);
  // Listeners bind once per root and always read the freshest state/closures.
  const activeIdRef = useRef(activeId);
  activeIdRef.current = activeId;
  const activeChangeRef = useRef(onActiveChange);
  activeChangeRef.current = onActiveChange;
  const dismissRef = useRef(onDismiss);
  dismissRef.current = onDismiss;

  // Clicking a highlight in the text opens the note popover right at the
  // fragment; the rail stays as the index and still focuses a fragment when
  // its note is clicked there.
  useEffect(() => {
    const root = rootRef.current;
    if (!root) return;
    const onClick = (event: Event) => {
      const target = (event.target as HTMLElement).closest("mark.artifact-ann") as HTMLElement | null;
      if (!target?.dataset.annId) return;
      event.preventDefault();
      const id = target.dataset.annId ?? "";
      activeChangeRef.current(activeIdRef.current === id ? "" : id);
    };
    root.addEventListener("click", onClick);
    return () => root.removeEventListener("click", onClick);
  }, [rootRef]);

  // Clicks outside the popover (and outside its mark) release the pin — the
  // same outside-dismiss the selection menu already follows.
  useEffect(() => {
    if (!activeId) return;
    const onDown = (event: MouseEvent) => {
      const target = event.target as HTMLElement;
      if (target.closest(popupSelector)) return;
      if (target.closest("mark.artifact-ann")) return;
      dismissRef.current();
    };
    document.addEventListener("mousedown", onDown);
    return () => document.removeEventListener("mousedown", onDown);
  }, [activeId, popupSelector]);

  // Anchor the popover to the active fragment's viewport rect (position:
  // fixed on the popover — document-space coordinates would shift by every
  // positioned ancestor, landing the popover far from the fragment): below
  // the mark when there is room, above when not; follow scroll/resize so it
  // stays glued to the text.
  useEffect(() => {
    if (!activeId || !activeItem) {
      setAnchor(null);
      return;
    }
    const place = () => {
      const mark = rootRef.current ? findAnnotationMark(rootRef.current, activeId) : null;
      if (!mark) {
        setAnchor(null);
        return;
      }
      const rect = mark.getBoundingClientRect();
      const below = window.innerHeight - rect.bottom;
      const openUp = below < 190 && below <= rect.top;
      setAnchor({
        left: Math.min(Math.max(12, rect.left), window.innerWidth - 372),
        top: openUp ? Math.max(12, rect.top - 6) : rect.bottom + 6,
        placement: openUp ? "above" : "below",
      });
    };
    place();
    const onMove = () => place();
    window.addEventListener("scroll", onMove, true);
    window.addEventListener("resize", onMove);
    return () => {
      window.removeEventListener("scroll", onMove, true);
      window.removeEventListener("resize", onMove);
    };
  }, [rootRef, activeId, activeItem, contentKey]);

  return { anchor };
}

// ── попап активного замечания ─────────────────────────────────────────────

export function AnnotationNotePopover<T extends AnnotationRecord>({ item, anchor, kindLabel, meta, editing, popoverRef, children }: {
  item: T;
  anchor: AnnotationPopoverAnchor;
  /** Локализованное имя вердикта (web: t(`artifacts.annotation_${kind}`)). */
  kindLabel: string;
  /** Строка автора и времени («author · 12:30»). */
  meta: string;
  /** Режим правки: строка «→ замена»/комментарий скрыты под формой. */
  editing?: boolean;
  popoverRef?: RefObject<HTMLDivElement | null>;
  /** Форма правки и кнопки действий платформы (editor chrome). */
  children?: ReactNode;
}) {
  return (
    <div
      ref={popoverRef}
      className={`artifact-note-popover${anchor.placement === "above" ? " above" : ""}`}
      style={{ left: anchor.left, top: anchor.top }}
      onMouseDown={(event) => event.preventDefault()}
    >
      <div className="artifact-note-popover-head">
        <strong style={{ fontSize: "0.75rem" }}>{kindLabel}</strong>
        <span style={{ fontSize: "0.68rem", color: "var(--tm-text-3)" }}>{meta}</span>
      </div>
      <blockquote className="artifact-note-popover-quote">{item.quote}</blockquote>
      {!editing && (
        <>
          {item.replacement && <p className="artifact-note-popover-line">→ {item.replacement}</p>}
          {item.comment && <p className="artifact-note-popover-line">{item.comment}</p>}
        </>
      )}
      {children}
    </div>
  );
}

// ── попап создания замечания по выделению (фазы: вердикт → черновик) ───────

/** Поля формы черновика по вердикту: «замена» — только для правки,
 *  комментарий — для всего, кроме быстрых вердиктов. */
export function fragmentNoteFields(kind: AnnotationKind): Array<"replacement" | "comment"> {
  if (kind === "approve" || kind === "reject") return [];
  return kind === "change" ? ["replacement", "comment"] : ["comment"];
}

/**
 * Попап создания замечания по выделению (эталон — Artifacts.tsx веба):
 * выбор вердикта иконками, затем черновик с цитатой. Общая разметка
 * `artifact-selection-menu*` / `artifact-annotation-editor*` и поведение;
 * иконки вердиктов, поля формы и кнопки действий — «кожа» платформы.
 */
export function FragmentNotePopup({ menu, draft, setDraft, kindLabel, icons, renderField, children }: {
  menu: FragmentNoteMenu;
  draft: FragmentNoteDraft | null;
  setDraft: (draft: FragmentNoteDraft | null) => void;
  /** Локализованное имя вердикта (web: t(`artifacts.annotation_${kind}`)). */
  kindLabel: (kind: AnnotationKind) => string;
  /** Иконки вердиктов платформы (web — Carbon, desktop — свои глифы). */
  icons: Record<AnnotationKind, ReactNode>;
  /** Поле формы платформы; по умолчанию — простой textarea. */
  renderField?: (
    field: "replacement" | "comment",
    value: string,
    onChange: (next: string) => void,
  ) => ReactNode;
  /** Кнопки действий платформы (сохранить/отмена) фазы черновика. */
  children?: ReactNode;
}) {
  // Клик по попапу не сбрасывает выделение документа (клик по полям ввода —
  // исключение: каретка принадлежит им).
  const holdSelection = (event: ReactMouseEvent<HTMLDivElement>) => {
    if (!(event.target as HTMLElement).closest("input, textarea")) event.preventDefault();
  };
  const style = { left: menu.x, top: menu.y };
  if (draft === null) {
    return (
      <div
        className={`artifact-selection-menu${menu.below ? " below" : ""}`}
        style={style}
        onMouseDown={holdSelection}
      >
        {ANNOTATION_KINDS.map((kind) => (
          <button
            key={kind}
            type="button"
            className={`artifact-ann-pick artifact-ann-pick-${kind}`}
            title={kindLabel(kind)}
            aria-label={kindLabel(kind)}
            onClick={() => setDraft({ quote: menu.quote, kind, comment: "", replacement: "" })}
          >
            {icons[kind]}
          </button>
        ))}
        <span className="artifact-ann-pick-divider" />
      </div>
    );
  }
  const setField = (field: "replacement" | "comment", next: string) =>
    setDraft(field === "replacement" ? { ...draft, replacement: next } : { ...draft, comment: next });
  return (
    <div
      className={`artifact-annotation-editor${menu.below ? " below" : ""}`}
      style={style}
      onMouseDown={holdSelection}
    >
      <div className="artifact-annotation-editor-title">{kindLabel(draft.kind)}</div>
      <blockquote>{draft.quote}</blockquote>
      {fragmentNoteFields(draft.kind).map((field) =>
        renderField ? (
          <Fragment key={field}>{renderField(field, draft[field], (next) => setField(field, next))}</Fragment>
        ) : (
          <textarea
            key={field}
            className="artifact-annotation-field"
            value={draft[field]}
            onChange={(event) => setField(field, event.target.value)}
            autoFocus
          />
        ),
      )}
      {children}
    </div>
  );
}

// ── список замечаний (рейл-индекс) ────────────────────────────────────────────────

function kindBorderLeft(kind: string): string {
  return kind === "reject" ? "var(--tm-danger)" : kind === "approve" ? "var(--tm-success)" : "var(--tm-amber)";
}

export function AnnotationList<T extends AnnotationRecord>({ items, activeId, title, kindLabel, meta, onSelect, renderActions }: {
  items: readonly T[];
  activeId: string;
  /** Заголовок индекса (web: «Review notes · N»). */
  title: ReactNode;
  /** Локализованное имя вердикта. */
  kindLabel: (kind: string) => string;
  /** Строка автора и времени. */
  meta: (item: T) => string;
  onSelect: (item: T) => void;
  /** Кнопки действий платформы (удаление и т.п.) после карточки. */
  renderActions?: (item: T) => ReactNode;
}) {
  return (
    <div className="artifact-review-rail">
      <div className="artifact-review-rail-header">{title}</div>
      {[...items].sort((a, b) => annotationKindPriority(a.kind) - annotationKindPriority(b.kind)).map((item) => (
        <div key={item.id} data-note-id={item.id}>
          <button
            className={`artifact-review-note${activeId === item.id ? " artifact-review-note-active" : ""}`}
            type="button"
            onClick={() => onSelect(item)}
            style={{ borderLeftColor: kindBorderLeft(item.kind), width: "calc(100% - 2rem)", display: "inline-block" }}
          >
            <strong style={{ fontSize: "0.75rem" }}>{kindLabel(item.kind)}</strong>
            <blockquote style={{ margin: "0.25rem 0", fontSize: "0.78rem" }}>{item.quote}</blockquote>
            {item.replacement && <p style={{ fontSize: "0.78rem" }}>→ {item.replacement}</p>}
            {item.comment && <p style={{ fontSize: "0.78rem" }}>{item.comment}</p>}
            <span style={{ fontSize: "0.68rem", color: "var(--tm-text-3)" }}>{meta(item)}</span>
          </button>
          {renderActions?.(item)}
        </div>
      ))}
    </div>
  );
}
