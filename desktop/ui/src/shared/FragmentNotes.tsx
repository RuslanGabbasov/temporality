/**
 * Попап создания замечания по выделению (§6.4 плана UX): выбор типа → черновик
 * с цитатой. Контроллер выделения — общий useFragmentNoteMenu
 * (@temporality/ui-core, эталон — веб), список/подсветка замечаний — общие
 * AnnotationList/метки из того же пакета; здесь только «кожа» формы.
 */

import {
  ANNOTATION_KINDS,
  type AnnotationKind,
  type FragmentNoteDraft,
  type FragmentNoteMenu,
} from "@temporality/ui-core";
import { Button, cx } from "../design";
import { useLocale } from "../i18n";
import type { MessageKey } from "../i18n";

const KIND_KEYS: Record<AnnotationKind, MessageKey> = {
  comment: "agents.noteKindComment",
  change: "agents.noteKindChange",
  approve: "agents.noteKindApprove",
  reject: "agents.noteKindReject",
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
