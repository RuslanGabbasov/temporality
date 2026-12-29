/**
 * Превью вызовов инструментов в трассе — общий контракт web и desktop
 * (docs/web-desktop-parity.md): «что показать картинкой или фрагментом файла»
 * решает одна функция, рендер у каждой платформы свой.
 *
 * Три источника, в порядке приоритета (эталон — debugger/src/TraceLayers):
 *  - сохранённые originals картинок в `data.images` события tool.completed
 *    (kernel/agent/traceimages.go): в describe-only mode это единственная
 *    визуальная запись того, что агент реально увидел;
 *  - картинка по пути инструмента (view_image / inspect_image) — фолбэк для
 *    старых событий без refs;
 *  - фрагмент файла у write_file / edit_file — компактный моноблок.
 *
 * Десктоп приходит сюда с полями `preview` события, которые собирает ядро
 * (cmd/agent-kernel/desktop_agentruns.go): run / tool / arguments / images.
 */

/** Ссылка на сохранённую картинку трассы (trace-images/<project>/<run>/…). */
export interface TraceImageRef {
  name: string;
  mime_type?: string;
  width?: number;
  height?: number;
  bytes?: number;
}

/** Что показать в строке трейса. */
export type TracePreviewRequest =
  | { kind: "trace-image"; run: string; images: TraceImageRef[] }
  | { kind: "image"; path: string }
  | { kind: "file"; path: string; content?: string };

/** Минимальная форма события, достаточно данных tool.* и id рана. */
export interface TracePreviewEventLike {
  type: string;
  data?: Record<string, unknown>;
  context?: { run?: string };
}

/**
 * События, у которых вообще может быть превью. Веб отдаёт tool.started /
 * tool.completed; десктоп склеивает старт в `tool.running` — покрываем оба,
 * чтобы оба клиента ходили через одну функцию.
 */
const PREVIEWABLE = new Set(["tool.started", "tool.running", "tool.completed"]);

/**
 * Маппинг события трассы на запрос превью. `null` — показывать нечего:
 * не тот тип события, нет id рана для endpoint'а картинок или ссылки битые
 * (сломанный <img> хуже честного отсутствия превью).
 */
export function tracePreviewOf(event: TracePreviewEventLike): TracePreviewRequest | null {
  if (!PREVIEWABLE.has(event.type)) return null;
  // Persisted originals of vision blocks: только завершённое событие знает
  // имена файлов — на tool.started/still-running их ещё нет.
  const images = event.data?.images;
  const run = typeof event.context?.run === "string" ? event.context.run : "";
  if (event.type === "tool.completed" && run && Array.isArray(images) && images.length > 0) {
    const refs = images.filter((ref): ref is TraceImageRef =>
      !!ref && typeof ref === "object" && typeof (ref as TraceImageRef).name === "string" && (ref as TraceImageRef).name !== "");
    if (refs.length > 0) return { kind: "trace-image", run, images: refs };
  }
  const tool = typeof event.data?.tool === "string" ? event.data.tool : "";
  let args: Record<string, unknown> | null = null;
  if (typeof event.data?.arguments === "string" && event.data.arguments.trim().startsWith("{")) {
    try {
      args = JSON.parse(event.data.arguments) as Record<string, unknown>;
    } catch {
      // Обрезанный ядром фрагмент — не разбирается, превью по нему не строим.
    }
  } else if (event.data?.arguments && typeof event.data.arguments === "object") {
    args = event.data.arguments as Record<string, unknown>;
  }
  if (!args) return null;
  if (tool === "view_image" || tool === "inspect_image") {
    const path = typeof args.path === "string" ? args.path.trim() : "";
    if (!path) return null;
    return { kind: "image", path: path.replace(/^\/workspace\//, "").replace(/^\//, "") };
  }
  if (tool === "write_file" || tool === "edit_file") {
    const path = typeof args.path === "string" ? args.path : "";
    const content = typeof args.content === "string"
      ? args.content
      : typeof args.new_string === "string"
        ? args.new_string
        : "";
    if (!content) return null;
    return { kind: "file", path: path || "untitled", content };
  }
  return null;
}

/** Ключ запроса: по нему перезагрузка — одна картинка, а не каждый рендер. */
export function tracePreviewKey(request: TracePreviewRequest): string {
  if (request.kind === "trace-image") return `trace-image:${request.run}:${request.images[0]?.name ?? ""}`;
  if (request.kind === "image") return `image:${request.path}`;
  return `file:${request.path}`;
}
