/**
 * Правила рендера артефактов: по mime и расширению имени выбирается режим
 * тела документа (markdown / текст с подсветкой / изображение / бинарник).
 */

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
