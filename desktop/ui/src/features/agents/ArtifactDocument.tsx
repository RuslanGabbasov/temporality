/**
 * Документ артефакта — унифицированный просмотр (эталон — веб): тело с
 * презентациями и диаграммами (@temporality/ui-core через слоты десктопа),
 * outline-дерево, замечания к фрагментам (метки, попап у метки, список-рейл,
 * создание по выделению). Здесь — только композиция и навигация приложения;
 * рендер и поведение живут в ui-core.
 */

import { useEffect, useRef } from "react";

import type { Artifact } from "../../api/types";
import type { ArtifactAnnotation } from "../../api/types";
import { Button, formatTime } from "../../design";
import { AnnotationList, AnnotationNotePopover, parseArtifactRef, type AnnotationKind } from "@temporality/ui-core";
import { ArtifactBody, DocumentOutline, FragmentNotePopup } from "../../shared";
import { useLocale, type MessageKey } from "../../i18n";
import { useArtifactAnnotations, type ArtifactNotes } from "./useArtifactAnnotations";

// Локализованные имена вердиктов (ключи i18n приложения).
const KIND_KEYS: Record<AnnotationKind, MessageKey> = {
  comment: "agents.noteKindComment",
  change: "agents.noteKindChange",
  approve: "agents.noteKindApprove",
  reject: "agents.noteKindReject",
};

export interface ArtifactDocumentProps {
  artifact: Artifact;
  content: string;
  /** Версия показанного тела — ей адресованы замечания. */
  version?: number;
  /** Просмотр активен (не сравнение и не правка) — работают замечания. */
  enabled?: boolean;
  /** Ссылка `artifact:<id>` в документе — открыть связанный артефакт (§6.2). */
  onArtifactRef?: (artifactId: string) => void;
  /** Левый рейл (содержание + замечания) видим (§3.2: сворачиваемый). */
  railOpen?: boolean;
}

export function ArtifactDocument({
  artifact,
  content,
  version,
  enabled = true,
  onArtifactRef,
  railOpen = true,
}: ArtifactDocumentProps) {
  const { t } = useLocale();
  // Тело документа — корень для outline (якоря, подсветка раздела) и для
  // меток замечаний (офсеты текста).
  const bodyRef = useRef<HTMLDivElement | null>(null);
  const notes = useArtifactAnnotations({
    artifactId: artifact.id,
    version,
    content,
    bodyRef,
    enabled: enabled && content !== "",
  });

  // Mention-чипы (@artifact:<id>) создаются общей декорацией тела уже после
  // рендера — React про них не знает, навигацию ведём делегированно.
  useEffect(() => {
    const root = bodyRef.current;
    if (!root || !onArtifactRef) return;
    const onClick = (event: Event) => {
      const anchor = (event.target as HTMLElement).closest("a.artifact-mention") as HTMLElement | null;
      const id = anchor?.dataset.artifactId ?? parseArtifactRef(anchor?.getAttribute("href") ?? undefined);
      if (!id) return;
      event.preventDefault();
      onArtifactRef(id);
    };
    root.addEventListener("click", onClick);
    return () => root.removeEventListener("click", onClick);
  }, [onArtifactRef]);

  const kindLabel = (kind: string) => t(KIND_KEYS[kind as AnnotationKind] ?? "agents.noteKindComment");
  const meta = (item: ArtifactAnnotation) => `${item.created_by} · ${formatTime(new Date(item.created_at))}`;

  return (
    <>
      <div className="artifact-viewer__body">
        {railOpen && (
          <aside className="artifact-viewer__rail">
            <DocumentOutline content={content} rootRef={bodyRef} />
            {notes.items.length > 0 && (
              <AnnotationList
                items={notes.items}
                activeId={notes.activeId}
                title={
                  <strong>
                    {t("agents.notesTitle")} · {notes.items.length}
                  </strong>
                }
                kindLabel={kindLabel}
                meta={meta}
                onSelect={notes.focus}
                renderActions={(item) => (
                  <Button size="sm" variant="ghost" onClick={() => void notes.remove(item.id)}>
                    {t("common.delete")}
                  </Button>
                )}
              />
            )}
            {notes.error !== undefined && <p className="danger-text">{notes.error}</p>}
          </aside>
        )}
        <div ref={bodyRef} className="artifact-viewer__doc">
          <ArtifactBody artifact={artifact} content={content} onArtifactRef={onArtifactRef} />
        </div>
      </div>
      {/* Содержимое активного замечания у фрагмента: цитата/замена/комментарий
          и удаление — чтение не требует прокрутки к рейлу. Скрыт, пока открыто
          создание нового — поверхности не сталкиваются. */}
      {notes.activeItem && notes.anchor && notes.menu === null && (
        <AnnotationNotePopover
          item={notes.activeItem}
          anchor={notes.anchor}
          kindLabel={kindLabel(notes.activeItem.kind)}
          meta={meta(notes.activeItem)}
        >
          <div className="chip-row">
            <Button size="sm" variant="ghost" onClick={() => void notes.remove(notes.activeItem!.id)}>
              {t("common.delete")}
            </Button>
          </div>
        </AnnotationNotePopover>
      )}
      {notes.menu !== null && (
        <FragmentNotePopup
          menu={notes.menu}
          draft={notes.draft}
          setDraft={notes.setDraft}
          busy={notes.busy}
          onSave={() => void notes.saveDraft()}
          onCancel={notes.close}
        />
      )}
    </>
  );
}

export type { ArtifactNotes };
