/**
 * Превью вызова инструмента в трассе десктопа: картинку, которую агент видел,
 * и фрагмент записанного файла рисует общий компонент ui-core
 * (`TracePreviewView`), а этот файл — только мост к нему:
 *
 *  - маппинг «событие → что показать» берётся из того же `tracePreviewOf`,
 *    что и в веб-дебаггере (debugger/src/TraceLayers → TracePreview);
 *  - картинки грузятся Tauri-командами `trace_image` (сохранённые originals)
 *    и `storage_read_file` (файл по пути рабочего каталога) в data-URL;
 *  - просмотрщик во весь экран — своя лампа, как у остальных картинок
 *    десктопа (Modal), потому что веб-шторка здесь не существует.
 *
 * Endpoints адресуются проектом: без `project` превью не строится, а не
 * уходит запросом в пустой id.
 */

import { useState } from "react";

import { getDesktopClient } from "../../api/client";
import type { AgentRunTraceEntry } from "../../api/types";
import { Modal } from "../../design";
import { highlightCode, languageFromMime } from "../../design/highlight";
import { useLocale } from "../../i18n";
import { tracePreviewOf, TracePreviewView, type TracePreviewRequest } from "@temporality/ui-core";

// Общие стили превью (там же переменные темы десктопа) — подключает этот файл,
// чтобы рендер и оформление не разъезжались между экранами трассы.
import "@temporality/ui-core/trace/preview.css";

/** Ответ обеих команд с картинкой: mime + base64, из них собирается data-URL. */
interface PreviewImagePayload {
  mime_type: string;
  base64: string;
}

/**
 * Запрос превью для строки трейса: поля `preview` события превращаются в
 * событие формата веб-дебаггера и прогоняются через общий `tracePreviewOf`.
 * `null` — показывать нечего: нет preview, не тот тип события или битые ссылки.
 * Отдельно экспортируется, потому что список строк (`RunTraceList`) решает по
 * нему, раскрывается ли строка вообще, — иначе пустая строка с превью
 * оставалась бы нераскрываемой.
 */
export function tracePreviewRequestOf(entry: AgentRunTraceEntry): TracePreviewRequest | null {
  const preview = entry.preview;
  if (preview === undefined) return null;
  return tracePreviewOf({
    type: entry.event,
    data: { tool: preview.tool, arguments: preview.arguments, images: preview.images },
    context: { run: preview.run },
  });
}

/** Состояние полноэкранного просмотрщика: картинка или полный текст фрагмента. */
type PreviewViewer =
  | { kind: "image"; src: string; title: string }
  | { kind: "text"; text: string; title: string };

export function TracePreview({ project, entry }: { project?: string; entry: AgentRunTraceEntry }) {
  const { t } = useLocale();
  // Лампа живёт дольше строки трассы, поэтому состояние — до ранних return:
  // порядок хуков не должен зависеть от данных записи.
  const [viewer, setViewer] = useState<PreviewViewer | null>(null);

  const request = tracePreviewRequestOf(entry);
  if (request === null) return null;
  // Без проекта endpoint'ам картинок неоткуда читать: молчим, а не сыпем
  // ошибками в каждую строку трассы.
  if (project === undefined || project === "") return null;
  // Копия для замыканий: сужение параметра внутри колбэка TS не сохраняет.
  const projectId = project;

  const loadImage = async (
    req: Extract<TracePreviewRequest, { kind: "trace-image" | "image" }>,
  ): Promise<string> => {
    const client = getDesktopClient();
    const payload =
      req.kind === "trace-image"
        ? await client.invoke<PreviewImagePayload>("trace_image", {
            project_id: projectId,
            run_id: req.run,
            name: req.images[0]?.name ?? "",
          })
        : await client.invoke<PreviewImagePayload>("storage_read_file", {
            project_id: projectId,
            area: "workspace",
            path: req.path,
          });
    // data-URL: <img> показывает ответ без второго запроса; ошибки инвока
    // уходят в отклонённый промис — компонент сам рисует labels.failed.
    return `data:${payload.mime_type};base64,${payload.base64}`;
  };

  return (
    <>
      <TracePreviewView
        request={request}
        loadImage={loadImage}
        labels={{
          loading: t("agents.runs.previewLoading"),
          failed: (error) => t("agents.runs.previewFailed", { error }),
          openFull: t("agents.runs.previewOpenFull"),
        }}
        // Язык фрагмента — по расширению пути: mime у ядра не приходит, а
        // аргументы write_file/edit_file содержат только путь и содержимое.
        highlightFragment={(content, path) => highlightCode(content, languageFromMime(undefined, path))}
        onOpenImage={(src, title) => setViewer({ kind: "image", src, title })}
        onOpenText={(text, title) => setViewer({ kind: "text", text, title })}
      />
      <Modal
        open={viewer !== null}
        size="lg"
        title={viewer?.title ?? ""}
        onClose={() => setViewer(null)}
      >
        {viewer?.kind === "image" ? (
          /* Клик по картинке закрывает лампу — привычный жест «зум на месте». */
          <img
            className="runs-preview-viewer__img"
            src={viewer.src}
            alt={viewer.title}
            onClick={() => setViewer(null)}
          />
        ) : viewer?.kind === "text" ? (
          <pre className="runs-preview-viewer__text">{viewer.text}</pre>
        ) : null}
      </Modal>
    </>
  );
}
