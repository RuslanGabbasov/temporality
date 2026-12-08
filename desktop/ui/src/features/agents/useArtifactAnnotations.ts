/**
 * Работа с замечаниями к фрагментам документа (§6.4 плана UX): загрузка и
 * сохранение через API (сервер — источник истины), подсветка фрагментов в
 * отрендеренном документе, навигация «замечание ↔ фрагмент» и создание по
 * выделению (useFragmentNoteMenu).
 */

import { useCallback, useEffect, useState, type RefObject } from "react";

import type { ArtifactAnnotation } from "../../api/types";
import {
  findAnnotationMark,
  stripAnnotationHighlights,
  wrapAnnotationRange,
  annotationKindPriority,
} from "../../shared/annotations";
import {
  useFragmentNoteMenu,
  type FragmentNoteDraft,
  type FragmentNoteMenu,
} from "../../shared/useFragmentNoteMenu";
import { useLocale } from "../../i18n";
import { addAnnotation, deleteAnnotation, loadAnnotations } from "./api";

export interface ArtifactNotes {
  items: ArtifactAnnotation[];
  activeId: string;
  menu: FragmentNoteMenu | null;
  draft: FragmentNoteDraft | null;
  setDraft: (draft: FragmentNoteDraft | null) => void;
  close: () => void;
  saveDraft: () => Promise<void>;
  remove: (id: string) => Promise<void>;
  focus: (id: string) => void;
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

  // Подсветка фрагментов: после каждого рендера тела перенаносим метки
  // (как в вебе: снять старые, проставить по офсетам версии) и включаем
  // активную.
  useEffect(() => {
    const root = bodyRef.current;
    if (!root) return;
    stripAnnotationHighlights(root);
    for (const item of items) wrapAnnotationRange(root, item);
    if (activeId !== "") {
      findAnnotationMark(root, activeId)?.classList.add("artifact-ann--active");
    }
  }, [items, activeId, content, bodyRef]);

  // Клик по метке фрагмента — переключение активного замечания.
  useEffect(() => {
    const root = bodyRef.current;
    if (!root) return;
    const onClick = (event: Event) => {
      const target = (event.target as HTMLElement).closest("mark.artifact-ann") as HTMLElement | null;
      const id = target?.dataset.annId;
      if (!id) return;
      setActiveId((current) => (current === id ? "" : id));
    };
    root.addEventListener("click", onClick);
    return () => root.removeEventListener("click", onClick);
  }, [bodyRef]);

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

  // «Перейти от замечания к месту документа» (§6.4): метка — якорь.
  const focus = useCallback(
    (id: string) => {
      setActiveId(id);
      const root = bodyRef.current;
      const mark = root ? findAnnotationMark(root, id) : null;
      if (mark) mark.scrollIntoView({ behavior: "smooth", block: "center" });
    },
    [bodyRef],
  );

  return { items, activeId, menu, draft, setDraft, close, saveDraft, remove, focus, busy, error };
}

function sortByAnchor(items: ArtifactAnnotation[]): ArtifactAnnotation[] {
  return [...items].sort(
    (a, b) => a.start_offset - b.start_offset || annotationKindPriority(a.kind) - annotationKindPriority(b.kind),
  );
}
