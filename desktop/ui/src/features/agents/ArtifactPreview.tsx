/**
 * Предпросмотр артефакта: тело документа (markdown, текст, изображения) в
 * модалке поверх текущего экрана. Открывается из чипов вложений в диалоге;
 * согласование остаётся в ArtifactsPanel, здесь — только просмотр и копирование.
 */

import { useEffect, useState } from "react";

import type { Artifact, ArtifactReviewCommand } from "../../api/types";
import { Badge, Button, EmptyState, Input, Markdown, Modal, Spinner, formatTime } from "../../design";
import { highlightCode, languageFromMime } from "../../design/highlight";
import { utf8ToBase64 } from "../../api/base64";
import { getDesktopClient } from "../../api/client";
import { loadArtifact } from "./api";
import { KIND_TITLES, REVIEW_TITLES, REVIEW_TONES } from "./artifactMeta";
import { useLocale } from "../../i18n";

export type PreviewKind = "markdown" | "text" | "image" | "binary";

const IMAGE_EXT_MIME: Record<string, string> = {
  png: "image/png",
  jpg: "image/jpeg",
  jpeg: "image/jpeg",
  gif: "image/gif",
  webp: "image/webp",
  svg: "image/svg+xml",
};

/**
 * Как рендерить тело артефакта. Бинарные вложения хранят base64 под
 * `application/octet-stream-base64`, реальный mime берём из расширения имени.
 */
export function previewKind(
  mimeType: string | undefined,
  title: string,
): { kind: PreviewKind; mime: string } {
  const mime = (mimeType ?? "").toLowerCase();
  if (mime.startsWith("image/")) {
    return { kind: "image", mime };
  }
  if (mime === "application/octet-stream-base64") {
    const ext = title.toLowerCase().split(".").pop() ?? "";
    const imageMime = IMAGE_EXT_MIME[ext];
    return imageMime ? { kind: "image", mime: imageMime } : { kind: "binary", mime };
  }
  if (mime === "" || mime === "text/markdown") {
    return { kind: "markdown", mime: "text/markdown" };
  }
  return { kind: "text", mime };
}

/** Тело артефакта по mime: markdown → рендер, текст → pre, изображение → data URL. */
export function ArtifactBody({ artifact, content }: { artifact: Artifact; content: string }) {
  const { t } = useLocale();
  const { kind, mime } = previewKind(artifact.mime_type, artifact.title);
  if (kind === "image") {
    return (
      <div className="artifact-preview__image">
        <img src={`data:${mime};base64,${content}`} alt={artifact.title} />
      </div>
    );
  }
  if (kind === "binary") {
    return <p className="muted">{t("agents.previewBinary")}</p>;
  }
  if (kind === "markdown") {
    return <Markdown content={content} />;
  }
  return (
    <pre
      className="artifact-content"
      dangerouslySetInnerHTML={{
        __html: highlightCode(content, languageFromMime(artifact.mime_type, artifact.title)),
      }}
    />
  );
}

/**
 * Сохранение артефакта файлом (в «Загрузки»): текст — utf-8,
 * изображения и бинарные вложения — их base64 как есть.
 */
export async function downloadArtifact(artifact: Artifact, content: string): Promise<string | null> {
  const { kind } = previewKind(artifact.mime_type, artifact.title);
  const data = kind === "markdown" || kind === "text" ? utf8ToBase64(content) : content;
  try {
    return await getDesktopClient().invoke<string>("save_artifact_file", {
      name: artifact.title,
      data_base64: data,
      dataBase64: data,
    });
  } catch {
    return null;
  }
}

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
}

export function ArtifactPreview({ artifact, onClose, onReview }: ArtifactPreviewProps) {
  const { t } = useLocale();
  const { artifact: full, loading } = useFullArtifact(artifact);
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

  const download = async () => {
    if (full === null || content === undefined) return;
    const path = await downloadArtifact(full, content);
    setSaveStatus(path !== null ? t("agents.downloadSaved", { path }) : t("agents.downloadFailed"));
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
            <ArtifactBody artifact={full} content={content} />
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
