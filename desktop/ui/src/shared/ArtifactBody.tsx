/**
 * Тело артефакта — общий блок (панель артефактов, предпросмотр, карточки в
 * чате): выбор рендера по mime (markdown / текст с подсветкой / изображение /
 * бинарник) — поведение единое для всех экранов.
 */

import type { Artifact } from "../api/types";
import { EmptyState, Markdown } from "../design";
import { highlightCode, languageFromMime } from "../design/highlight";
import { useLocale } from "../i18n";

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

export function ArtifactBody({ artifact, content }: { artifact: Artifact; content: string }) {
  const { t } = useLocale();
  const { kind, mime } = previewKind(artifact.mime_type, artifact.title);
  if (content === "") {
    return <EmptyState compact title={t("agents.previewEmpty")} />;
  }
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
