/**
 * Общий рендер превью трассы (web + desktop): картинка, которую агент видел,
 * или фрагмент записанного файла — рядом с телом вызова инструмента.
 *
 * Компонент ничего не знает о транспорте: платформа отдаёт готовый URL
 * через `loadImage` (веб — fetch с bearer-токеном, десктоп — Tauri-команда
 * с base64) и свой просмотрщик во весь экран через `onOpen*`. Стили
 * подключает приложение: `@temporality/ui-core/trace/preview.css` — там же
 * переменные с двойным запасом (--tm-* веб-темы, --color-* токены десктопа).
 */

import { useEffect, useRef, useState, type MouseEvent } from "react";

import { tracePreviewKey, type TracePreviewRequest } from "./preview";

/** Сколько символов фрагмента файла показывать до кнопки «открыть полностью». */
const FRAGMENT_LIMIT = 600;

export interface TracePreviewLabels {
  /** Пока картинка грузится. */
  loading: string;
  /** Картинку не удалось получить: {error} подставляется вызывающим. */
  failed: (error: string) => string;
  /** Кнопка раскрытия длинного фрагмента файла. */
  openFull: string;
}

export interface TracePreviewViewProps {
  request: TracePreviewRequest;
  /**
   * Загрузка картинки в URL для `<img>`. Blob-URL компонент закрывает сам
   * при размонтировании, data-URL трогать не нужно.
   */
  loadImage: (request: Extract<TracePreviewRequest, { kind: "trace-image" | "image" }>) => Promise<string>;
  labels: TracePreviewLabels;
  /** Подсветка фрагмента файла: у каждой платформы свой highlight.js. */
  highlightFragment?: (content: string, path: string) => string;
  /** Открыть картинку во весь экран — лампа своя у каждой платформы. */
  onOpenImage: (src: string, title: string) => void;
  /** Открыть полный текст фрагмента. */
  onOpenText: (text: string, title: string) => void;
  className?: string;
}

export function TracePreviewView({
  request,
  loadImage,
  labels,
  highlightFragment,
  onOpenImage,
  onOpenText,
  className,
}: TracePreviewViewProps) {
  // Ссылки на свежие пропсы: эффект перезагружается по ключу запроса, а не по
  // идентичности объекта — родитель строит request заново на каждом рендере.
  const latest = useRef({ request, loadImage });
  latest.current = { request, loadImage };

  const isImage = request.kind === "trace-image" || request.kind === "image";
  const [src, setSrc] = useState<string | null>(null);
  const [error, setError] = useState("");
  const imageKey = isImage ? tracePreviewKey(request) : "";

  useEffect(() => {
    if (imageKey === "") return;
    let alive = true;
    let loaded: string | null = null;
    setSrc(null);
    setError("");
    latest.current
      .loadImage(latest.current.request as Extract<TracePreviewRequest, { kind: "trace-image" | "image" }>)
      .then((url) => {
        if (!alive) {
          if (url.startsWith("blob:")) URL.revokeObjectURL(url);
          return;
        }
        loaded = url;
        setSrc(url);
      })
      .catch((cause: unknown) => {
        if (alive) setError(cause instanceof Error ? cause.message : String(cause));
      });
    return () => {
      alive = false;
      if (loaded !== null && loaded.startsWith("blob:")) URL.revokeObjectURL(loaded);
    };
  }, [imageKey]);

  const classes = className === undefined ? "tp-preview" : `tp-preview ${className}`;

  if (isImage) {
    const title = request.kind === "trace-image" ? (request.images[0]?.name ?? "image") : request.path;
    return (
      <div className={classes}>
        {src !== null ? (
          <img
            className="tp-preview__img"
            src={src}
            alt={title}
            onClick={() => onOpenImage(src, title)}
          />
        ) : error !== "" ? (
          <span className="tp-preview__error">{labels.failed(error)}</span>
        ) : (
          <span className="tp-preview__loading">{labels.loading}</span>
        )}
      </div>
    );
  }

  const content = request.content ?? "";
  if (content.trim() === "") return null;
  const truncated = content.length > FRAGMENT_LIMIT;
  const shown = truncated ? content.slice(0, FRAGMENT_LIMIT) : content;
  const open = (event: MouseEvent) => {
    event.stopPropagation();
    onOpenText(content, request.path);
  };
  // Подсветка отдаётся готовым HTML (её пишет платформенный highlight.js);
  // без неё текст рендерится как есть — он уже экранирован вызывающим или
  // приходит обычным текстовым полем.
  const fragmentProps =
    highlightFragment === undefined
      ? { children: shown }
      : { dangerouslySetInnerHTML: { __html: highlightFragment(shown, request.path) } };
  return (
    <div className={classes}>
      <pre className="tp-preview__fragment hljs" onClick={open} {...fragmentProps} />
      {truncated && (
        <button type="button" className="tp-preview__more" onClick={open}>
          {labels.openFull}
        </button>
      )}
    </div>
  );
}
