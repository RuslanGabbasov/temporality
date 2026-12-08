/**
 * Предпросмотр артефакта: тело документа (markdown, текст, изображения) в
 * модалке поверх текущего экрана. Открывается из чипов вложений в диалоге;
 * согласование остаётся в ArtifactsPanel, здесь — только просмотр и копирование.
 */

import { useEffect, useRef, useState } from "react";

import type { Artifact, ArtifactReviewCommand } from "../../api/types";
import { Badge, Button, EmptyState, Input, Modal, Spinner, formatTime } from "../../design";
import { ArtifactBody, AnnotationList, DocumentOutline, FragmentNotePopup, KIND_TITLES, REVIEW_TITLES, REVIEW_TONES } from "../../shared";
import { useArtifactAnnotations } from "./useArtifactAnnotations";
import { downloadArtifact, loadArtifact } from "./api";
import { useLocale } from "../../i18n";

/**
 * Артефакт с телом документа: встроенный контент используется сразу, полный
 * объект дозагружается по id (сервер отдаёт content только в GET по id).
 */
export function useFullArtifact(
  artifact: Artifact | null | undefined,
): { artifact: Artifact | null; loading: boolean } {
  const [loaded, setLoaded] = useState<{ id: string; full: Artifact | null } | null>(null);
  const id = artifact?.id;
  const embedded = artifact?.content;

  useEffect(() => {
    if (!id || embedded !== undefined) {
      setLoaded(null);
      return;
    }
    let cancelled = false;
    setLoaded(null);
    void loadArtifact(id).then((full) => {
      if (!cancelled) setLoaded({ id, full });
    });
    return () => {
      cancelled = true;
    };
  }, [id, embedded]);

  const resolved = loaded && loaded.id === id ? loaded.full : null;
  if (!artifact) {
    return { artifact: null, loading: false };
  }
  if (resolved === null) {
    return {
      artifact,
      loading: embedded === undefined && (loaded === null || loaded.id !== id),
    };
  }
  // Полезная нагрузка (контент, версии) — из загрузки, состояние (решение по
  // ревью, заголовок) — из списка: список обновляется сразу после действий.
  return {
    artifact: {
      ...resolved,
      ...artifact,
      content: artifact.content ?? resolved.content,
      versions: artifact.versions.length > 0 ? artifact.versions : resolved.versions,
    },
    loading: embedded === undefined && (loaded === null || loaded.id !== id),
  };
}

export interface ArtifactPreviewProps {
  /** Известный артефакт (чип сообщения); контент дозагружается по id. */
  artifact: Artifact | null;
  onClose: () => void;
  /** Решение по текущей версии (согласование есть и в ArtifactsPanel). */
  onReview?: (artifact: Artifact, action: ArtifactReviewCommand["action"], comment: string) => void;
  /** Ссылка `artifact:<id>` внутри документа — открыть связанный артефакт (§6.2). */
  onOpenArtifact?: (id: string) => void;
}

export function ArtifactPreview({ artifact, onClose, onReview, onOpenArtifact }: ArtifactPreviewProps) {
  const { t } = useLocale();
  const { artifact: full, loading } = useFullArtifact(artifact);
  const bodyRef = useRef<HTMLDivElement | null>(null);
  const [copied, setCopied] = useState(false);
  const [reviewComment, setReviewComment] = useState("");
  const [saveStatus, setSaveStatus] = useState<string | null>(null);

  useEffect(() => {
    setSaveStatus(null);
  }, [artifact?.id]);

  useEffect(() => {
    if (!copied) return;
    const timer = setTimeout(() => setCopied(false), 1500);
    return () => clearTimeout(timer);
  }, [copied]);

  const content = full?.content;
  const version = full ? (full.versions ?? []).find((v) => v.id === full.current_version)?.version : undefined;
  // Замечания к фрагментам (§6.4) — тот же сценарий, что и в панели артефактов.
  const notes = useArtifactAnnotations({
    artifactId: full?.id,
    version,
    content: content ?? "",
    bodyRef,
    enabled: content !== undefined && content !== "",
  });

  const download = async () => {
    if (full === null || content === undefined) return;
    try {
      const path = await downloadArtifact(full, content);
      setSaveStatus(path !== "" ? t("agents.downloadSaved", { path }) : t("agents.downloadFailed"));
    } catch (error) {
      setSaveStatus(
        `${t("agents.downloadFailed")}: ${error instanceof Error ? error.message : String(error)}`,
      );
    }
  };

  return (
    <Modal
      open={full !== null}
      title={full?.title ?? ""}
      onClose={onClose}
      size="lg"
      footer={
        <>
          {saveStatus !== null && <span className="muted">{saveStatus}</span>}
          <Button
            variant="secondary"
            disabled={!content}
            onClick={() => {
              if (!content) return;
              void navigator.clipboard.writeText(content).then(() => setCopied(true));
            }}
          >
            {copied ? t("common.copied") : t("common.copy")}
          </Button>
          <Button variant="secondary" disabled={!content} onClick={() => void download()}>
            {t("agents.download")}
          </Button>
        </>
      }
    >
      {full && (
        <>
          <div className="dialog-pane__meta">
            <Badge tone="neutral">{t(KIND_TITLES[full.kind])}</Badge>
            <Badge tone={REVIEW_TONES[full.review_state]}>{t(REVIEW_TITLES[full.review_state])}</Badge>
            {version !== undefined && <Badge tone="info">{t("agents.previewVersion", { version })}</Badge>}
            {full.mime_type && <Badge tone="neutral">{full.mime_type}</Badge>}
            {full.size_bytes !== undefined && (
              <Badge tone="neutral">{t("agents.sizeKb", { size: Math.round(full.size_bytes / 1024) })}</Badge>
            )}
            <Badge tone="neutral">{formatTime(new Date(full.created_at))}</Badge>
          </div>
          {loading ? (
            <Spinner label={t("agents.loading")} />
          ) : content ? (
            <>
              <div className="artifact-viewer__body">
                <aside className="artifact-viewer__rail">
                  <DocumentOutline content={content} rootRef={bodyRef} />
                  <AnnotationList
                    items={notes.items}
                    activeId={notes.activeId}
                    onActivate={notes.focus}
                    onDelete={(id) => void notes.remove(id)}
                  />
                  {notes.error !== undefined && <p className="danger-text">{notes.error}</p>}
                </aside>
                <div ref={bodyRef} className="artifact-viewer__doc">
                  <ArtifactBody artifact={full} content={content} onArtifactRef={onOpenArtifact} />
                </div>
              </div>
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
          ) : (
            <EmptyState compact title={t("agents.previewEmpty")} />
          )}
          {onReview && (
            <div className="artifact-preview__review">
              <Input
                value={reviewComment}
                onValueChange={setReviewComment}
                placeholder={t("agents.reviewCommentPlaceholder")}
              />
              <div className="chip-row">
                <Button
                  size="sm"
                  variant="primary"
                  onClick={() => {
                    onReview(full, "approve", reviewComment.trim());
                    setReviewComment("");
                  }}
                >
                  {t("agents.approve")}
                </Button>
                <Button
                  size="sm"
                  variant="danger"
                  onClick={() => {
                    onReview(full, "reject", reviewComment.trim());
                    setReviewComment("");
                  }}
                >
                  {t("agents.reject")}
                </Button>
                <Button
                  size="sm"
                  variant="secondary"
                  onClick={() => {
                    onReview(full, "request_changes", reviewComment.trim());
                    setReviewComment("");
                  }}
                >
                  {t("agents.requestChanges")}
                </Button>
              </div>
            </div>
          )}
        </>
      )}
    </Modal>
  );
}
