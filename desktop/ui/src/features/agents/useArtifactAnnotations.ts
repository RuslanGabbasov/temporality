/**
 * Работа с замечаниями к фрагментам документа (§6.4 плана UX): загрузка и
 * сохранение через API (сервер — источник истины). Подсветка фрагментов,
 * метки, попап активного замечания и навигация «замечание ↔ фрагмент» —
 * общая логика @temporality/ui-core (эталон — веб): useArtifactBodyDecorations,
 * useAnnotationNoteAnchor, focusAnnotationRange, useFragmentNoteMenu.
 */

import { useCallback, useEffect, useState, type RefObject } from "react";

import type { ArtifactAnnotation } from "../../api/types";
import {
  annotationKindPriority,
  focusAnnotationRange,
  useAnnotationNoteAnchor,
  useArtifactBodyDecorations,
  useFragmentNoteMenu,
  type AnnotationPopoverAnchor,
  type FragmentNoteDraft,
  type FragmentNoteMenu,
} from "@temporality/ui-core";
import { useLocale } from "../../i18n";
import { addAnnotation, deleteAnnotation, loadAnnotations } from "./api";

export interface ArtifactNotes {
  items: ArtifactAnnotation[];
  activeId: string;
  /** Активное замечание и якорь его попапа у фрагмента (клик по метке). */
  activeItem: ArtifactAnnotation | undefined;
  anchor: AnnotationPopoverAnchor | null;
  setActive: (id: string) => void;
  menu: FragmentNoteMenu | null;
  draft: FragmentNoteDraft | null;
  setDraft: (draft: FragmentNoteDraft | null) => void;
  close: () => void;
  saveDraft: () => Promise<void>;
  remove: (id: string) => Promise<void>;
  focus: (item: ArtifactAnnotation) => void;
  busy: boolean;
  error?: string;
}

export function useArtifactAnnotations(opts: {
  artifactId: string | undefined;
  version: number | undefined;
  /** Показанное тело документа — по нему проставляются метки фрагментов. */
  content: string;
  bodyRef: RefObject<HTMLElement | null>;
  enabled: boolean;
}): ArtifactNotes {
  const { artifactId, version, content, bodyRef, enabled } = opts;
  const { t } = useLocale();
  const [items, setItems] = useState<ArtifactAnnotation[]>([]);
  const [activeId, setActiveId] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | undefined>();
  const { menu, draft, setDraft, close } = useFragmentNoteMenu({
    enabled: enabled && artifactId !== undefined && version !== undefined,
    rootRef: bodyRef,
    // Селекторы «своих» попапов (.artifact-selection-menu/.artifact-annotation-editor)
    // — дефолт ui-core, разметка попапа та же: свёртывание выделения при вводе
    // в попап создания — не отмена.
  });

  // Замечания версии; ошибка честно показывается, а не маскируется пустым
  // списком (§2.4).
  useEffect(() => {
    if (artifactId === undefined || version === undefined) return;
    let cancelled = false;
    loadAnnotations(artifactId, version)
      .then((list) => {
        if (cancelled) return;
        setItems(sortByAnchor(list));
        setError(undefined);
      })
      .catch((err: unknown) => {
        if (!cancelled) setError(err instanceof Error ? err.message : String(err));
      });
    return () => {
      cancelled = true;
    };
  }, [artifactId, version]);

  // Метки фрагментов и mention-чипы поверх тела: снять/перенаносить после
  // каждого рендера — общая логика ui-core (как в вебе).
  useArtifactBodyDecorations({ enabled, rootRef: bodyRef, content, marks: items, activeId });

  const activeItem = activeId !== "" ? items.find((item) => item.id === activeId) : undefined;
  // Клик по метке — попап с содержанием замечания; клик вне — снять выбор.
  const { anchor } = useAnnotationNoteAnchor({
    rootRef: bodyRef,
    activeId,
    activeItem,
    contentKey: content,
    onActiveChange: setActiveId,
    onDismiss: () => setActiveId(""),
  });

  const saveDraft = useCallback(async () => {
    if (menu === null || draft === null || artifactId === undefined || version === undefined) return;
    setBusy(true);
    try {
      const created = await addAnnotation(artifactId, {
        version,
        start_offset: menu.start,
        end_offset: menu.end,
        kind: draft.kind,
        quote: menu.quote,
        replacement: draft.replacement.trim() || undefined,
        comment: draft.comment.trim() || undefined,
      });
      setItems((prev) => sortByAnchor([...prev, created]));
      setActiveId(created.id);
      setError(undefined);
      close();
    } catch (err) {
      setError(t("agents.noteSaveFailed"));
    } finally {
      setBusy(false);
    }
  }, [menu, draft, artifactId, version, close, t]);

  const remove = useCallback(
    async (id: string) => {
      if (artifactId === undefined) return;
      try {
        await deleteAnnotation(artifactId, id);
        setItems((prev) => prev.filter((item) => item.id !== id));
        setActiveId((current) => (current === id ? "" : current));
        setError(undefined);
      } catch {
        setError(t("agents.noteDeleteFailed"));
      }
    },
    [artifactId, t],
  );

  // «Перейти от замечания к месту документа» (§6.4): метка — якорь, поиск
  // по офсетам/цитате — общая навигация ui-core.
  const focus = useCallback(
    (item: ArtifactAnnotation) => {
      setActiveId(item.id);
      const root = bodyRef.current;
      if (root) focusAnnotationRange(root, item);
    },
    [bodyRef],
  );

  return { items, activeId, activeItem, anchor, setActive: setActiveId, menu, draft, setDraft, close, saveDraft, remove, focus, busy, error };
}

function sortByAnchor(items: ArtifactAnnotation[]): ArtifactAnnotation[] {
  return [...items].sort(
    (a, b) => a.start_offset - b.start_offset || annotationKindPriority(a.kind) - annotationKindPriority(b.kind),
  );
}
