/**
 * Замечания к фрагментам (§6.4 плана UX): попап создания по выделению
 * (выбор типа → черновик с цитатой) и список замечаний с навигацией к
 * фрагментам и состоянием обработки. Визуализация — дизайн-токены приложения.
 */

import type { ArtifactAnnotation } from "../api/types";
import { Badge, Button, cx, formatTime } from "../design";
import type { BadgeTone } from "../design";
import { useLocale } from "../i18n";
import type { MessageKey } from "../i18n";
import { squashQuestion } from "@temporality/ui-core";
import { ANNOTATION_KINDS, type AnnotationKind } from "./annotations";
import type { FragmentNoteDraft, FragmentNoteMenu } from "./useFragmentNoteMenu";

const KIND_KEYS: Record<AnnotationKind, MessageKey> = {
  comment: "agents.noteKindComment",
  change: "agents.noteKindChange",
  approve: "agents.noteKindApprove",
  reject: "agents.noteKindReject",
};

const KIND_TONES: Record<string, BadgeTone> = {
  comment: "neutral",
  change: "warning",
  approve: "success",
  reject: "danger",
};

/** Попап создания замечания по выделению: сначала выбор типа, затем черновик. */
export function FragmentNotePopup({
  menu,
  draft,
  setDraft,
  busy,
  onSave,
  onCancel,
}: {
  menu: FragmentNoteMenu;
  draft: FragmentNoteDraft | null;
  setDraft: (draft: FragmentNoteDraft | null) => void;
  busy: boolean;
  onSave: () => void;
  onCancel: () => void;
}) {
  const { t } = useLocale();
  const style = { left: menu.x, top: menu.y };
  if (draft === null) {
    return (
      <div
        className="doc-note-menu"
        style={style}
        onMouseDown={(event) => event.preventDefault()}
        role="menu"
      >
        {ANNOTATION_KINDS.map((kind) => (
          <button
            key={kind}
            type="button"
            className={cx("doc-note-menu__pick", `doc-note-menu__pick--${kind}`)}
            onClick={() => setDraft({ quote: menu.quote, kind, comment: "", replacement: "" })}
          >
            {t(KIND_KEYS[kind])}
          </button>
        ))}
      </div>
    );
  }
  return (
    <div
      className={cx("doc-note-editor", menu.below && "doc-note-editor--below")}
      style={style}
      onMouseDown={(event) => {
        // Сохраняем выделение документа: клик по форме не должен его сбрасывать.
        if (!(event.target as HTMLElement).closest("input, textarea")) event.preventDefault();
      }}
    >
      <div className="doc-note-editor__title">{t(KIND_KEYS[draft.kind])}</div>
      <blockquote className="doc-note-editor__quote">{draft.quote}</blockquote>
      {draft.kind === "change" && (
        <textarea
          className="composer__input"
          placeholder={t("agents.noteReplacement")}
          value={draft.replacement}
          onChange={(event) => setDraft({ ...draft, replacement: event.target.value })}
          autoFocus
        />
      )}
      {draft.kind !== "approve" && draft.kind !== "reject" && (
        <textarea
          className="composer__input"
          placeholder={t("agents.addComment")}
          value={draft.comment}
          disabled={busy}
          onChange={(event) => setDraft({ ...draft, comment: event.target.value })}
          autoFocus={draft.kind !== "change"}
        />
      )}
      <div className="chip-row">
        <Button
          size="sm"
          variant="primary"
          disabled={busy || (draft.kind === "change" && !draft.replacement.trim())}
          onClick={onSave}
        >
          {t("common.save")}
        </Button>
        <Button size="sm" variant="ghost" onClick={onCancel}>
          {t("common.cancel")}
        </Button>
      </div>
    </div>
  );
}

/** Список замечаний документа: переход к фрагменту, состояние обработки, удаление. */
export function AnnotationList({
  items,
  activeId,
  onActivate,
  onDelete,
}: {
  items: ArtifactAnnotation[];
  activeId: string;
  onActivate: (id: string) => void;
  onDelete: (id: string) => void;
}) {
  const { t } = useLocale();
  return (
    <section className="annotation-list">
      <h3 className="context-block__title">{t("agents.notesTitle")}</h3>
      {items.length === 0 && <p className="muted">{t("agents.notesEmpty")}</p>}
      {items.map((item) => (
        <div
          key={item.id}
          className={cx("annotation-list__item", activeId === item.id && "annotation-list__item--active")}
          role="button"
          tabIndex={0}
          onClick={() => onActivate(item.id)}
          onKeyDown={(event) => {
            if (event.key === "Enter" || event.key === " ") onActivate(item.id);
          }}
        >
          <span className="chip-row">
            <Badge tone={KIND_TONES[item.kind] ?? "neutral"}>{t(KIND_KEYS[item.kind as AnnotationKind] ?? "agents.noteKindComment")}</Badge>
            {item.resolved === true && <Badge tone="success">{t("agents.noteResolved")}</Badge>}
          </span>
          <span className="annotation-list__quote">{squashQuestion(item.quote, 80)}</span>
          {item.comment !== undefined && item.comment !== "" && (
            <span className="annotation-list__comment">{item.comment}</span>
          )}
          <span className="muted">
            {t("agents.createdBy", { name: item.created_by })} · {formatTime(new Date(item.created_at))}
          </span>
          <span className="chip-row">
            <Button
              size="sm"
              variant="ghost"
              onClick={(event) => {
                event.stopPropagation();
                onDelete(item.id);
              }}
            >
              {t("common.delete")}
            </Button>
          </span>
        </div>
      ))}
    </section>
  );
}
