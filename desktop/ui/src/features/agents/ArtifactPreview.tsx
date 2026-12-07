/**
 * Предпросмотр артефакта: тело документа (markdown, текст, изображения) в
 * модалке поверх текущего экрана. Открывается из чипов вложений в диалоге;
 * согласование остаётся в ArtifactsPanel, здесь — только просмотр и копирование.
 */

import { useEffect, useState } from "react";

import type { Artifact } from "../../api/types";
import { Badge, Button, EmptyState, Markdown, Modal, Spinner, formatTime } from "../../design";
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
  return <pre className="artifact-content">{content}</pre>;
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

  if (!artifact) {
    return { artifact: null, loading: false };
  }
  const resolved = loaded && loaded.id === id ? loaded.full : null;
  return {
    artifact: resolved ? { ...artifact, ...resolved } : artifact,
    loading: embedded === undefined && (loaded === null || loaded.id !== id),
  };
}

export interface ArtifactPreviewProps {
  /** Известный артефакт (чип сообщения); контент дозагружается по id. */
  artifact: Artifact | null;
  onClose: () => void;
}

export function ArtifactPreview({ artifact, onClose }: ArtifactPreviewProps) {
  const { t } = useLocale();
  const { artifact: full, loading } = useFullArtifact(artifact);
  const [copied, setCopied] = useState(false);

  useEffect(() => {
    if (!copied) return;
    const timer = setTimeout(() => setCopied(false), 1500);
    return () => clearTimeout(timer);
  }, [copied]);

  const content = full?.content;
  const version = full ? (full.versions ?? []).find((v) => v.id === full.current_version)?.version : undefined;

  return (
    <Modal
      open={full !== null}
      title={full?.title ?? ""}
      onClose={onClose}
      size="lg"
      footer={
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
        </>
      )}
    </Modal>
  );
}
