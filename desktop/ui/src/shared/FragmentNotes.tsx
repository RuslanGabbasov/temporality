/**
 * Попап создания замечания по выделению (§6.4 плана UX): выбор вердикта →
 * черновик с цитатой. Структура и поведение — общий FragmentNotePopup
 * (@temporality/ui-core, эталон — веб); здесь только «кожа» платформы:
 * иконки вердиктов, поля формы и кнопки действий.
 */

import type { ReactNode } from "react";

import {
  FragmentNotePopup as FragmentNotePopupView,
  type AnnotationKind,
  type FragmentNoteDraft,
  type FragmentNoteMenu,
} from "@temporality/ui-core";
import { Button } from "../design";
import { useLocale } from "../i18n";
import type { MessageKey } from "../i18n";

/** Локализованные имена вердиктов (ключи i18n приложения). */
export const NOTE_KIND_KEYS: Record<AnnotationKind, MessageKey> = {
  comment: "agents.noteKindComment",
  change: "agents.noteKindChange",
  approve: "agents.noteKindApprove",
  reject: "agents.noteKindReject",
};

const KIND_COLORS: Record<AnnotationKind, string> = {
  comment: "var(--color-warning)",
  change: "var(--color-accent)",
  approve: "var(--color-success)",
  reject: "var(--color-danger)",
};

function Icon({ path, color }: { path: ReactNode; color: string }) {
  return (
    <svg
      width="20"
      height="20"
      viewBox="0 0 24 24"
      fill="none"
      stroke={color}
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      {path}
    </svg>
  );
}

// Вердикты читаются иконками, как в веб-эталоне: 💬 примечание, ✏️ правка,
// ✓ одобрить, ✗ отклонить; цвет — по вердикту.
const KIND_ICONS: Record<AnnotationKind, ReactNode> = {
  comment: (
    <Icon
      color={KIND_COLORS.comment}
      path={<path d="M21 15a3 3 0 0 1-3 3H8l-5 4V6a3 3 0 0 1 3-3h12a3 3 0 0 1 3 3z" />}
    />
  ),
  change: (
    <Icon
      color={KIND_COLORS.change}
      path={
        <>
          <path d="M12 20h9" />
          <path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4z" />
        </>
      }
    />
  ),
  approve: <Icon color={KIND_COLORS.approve} path={<path d="M20 6L9 17l-5-5" />} />,
  reject: (
    <Icon
      color={KIND_COLORS.reject}
      path={
        <>
          <path d="M18 6L6 18" />
          <path d="M6 6l12 12" />
        </>
      }
    />
  ),
};

/** Попап создания замечания по выделению: сначала выбор вердикта, затем черновик. */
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
  return (
    <FragmentNotePopupView
      menu={menu}
      draft={draft}
      setDraft={setDraft}
      kindLabel={(kind) => t(NOTE_KIND_KEYS[kind])}
      icons={KIND_ICONS}
      renderField={(field, value, onChange) => (
        <textarea
          className="composer__input"
          placeholder={field === "replacement" ? t("agents.noteReplacement") : t("agents.addComment")}
          value={value}
          disabled={busy}
          onChange={(event) => onChange(event.target.value)}
          // Свёртывание выделения при вводе — не отмена (useFragmentNoteMenu),
          // поэтому поле фокусируется; при правке сначала «замена».
          autoFocus={field === "replacement" || draft?.kind !== "change"}
        />
      )}
    >
      <div className="chip-row">
        <Button
          size="sm"
          variant="primary"
          disabled={busy || (draft?.kind === "change" && !draft.replacement.trim())}
          onClick={onSave}
        >
          {t("common.save")}
        </Button>
        <Button size="sm" variant="ghost" onClick={onCancel}>
          {t("common.cancel")}
        </Button>
      </div>
    </FragmentNotePopupView>
  );
}
