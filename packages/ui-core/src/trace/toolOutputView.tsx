/**
 * Общий рендер тела вызова инструмента (web + desktop): JSON с отступами и
 * подсветкой, консоль с ANSI-цветами и статусом выхода, документ — разметкой.
 * Одно и то же серым текстом человек разбирает глазами по символу, поэтому
 * рендер один, а подсветка и markdown-стек приходят с платформы.
 *
 * Стили подключает приложение: `@temporality/ui-core/trace/toolOutput.css`
 * (переменные с двойным запасом --tm-* / --color-*).
 */

import { type CSSProperties, type ReactNode } from "react";

import { type AnsiSegment } from "./ansi";
import { classifyOutput, exitCodeOf, parseConsoleLines, prettyJson } from "./toolOutput";

export interface ToolOutputLabels {
  /** Заголовок блока консоли («Вывод консоли»). */
  console: string;
  /** Код выхода в шапке блока («код выхода 0»). */
  exitCode: (code: number) => string;
  /** Метка JSON-блока. */
  json: string;
}

export interface ToolOutputViewProps {
  /** Что вывел инструмент: тело вызова целиком. */
  text: string;
  labels: ToolOutputLabels;
  /** Подсветка JSON — свой highlight.js у платформы. Без неё — plain text. */
  highlightJson?: (json: string) => string;
  /** Рендер markdown-документа — свой стек у платформы. Без него — plain text. */
  renderMarkdown?: (content: string) => ReactNode;
  className?: string;
}

function cx(...parts: Array<string | false | undefined>): string {
  return parts.filter((part) => part !== undefined && part !== false && part !== "").join(" ");
}

/** Стили сегмента: 256-цветный и truecolor не выразить классом — они
 *  инлайном; базовые цвета уходят атрибутом, их красит тема платформы. */
function segmentProps(segment: AnsiSegment): { style?: CSSProperties; "data-color"?: string } {
  const style: CSSProperties = {};
  if (segment.rgb !== undefined) style.color = segment.rgb;
  if (segment.bold === true) style.fontWeight = 600;
  const props: { style?: CSSProperties; "data-color"?: string } = {};
  if (Object.keys(style).length > 0) props.style = style;
  if (segment.color !== undefined) props["data-color"] = `ansi-${segment.color}`;
  return props;
}

export function ToolOutputView({ text, labels, highlightJson, renderMarkdown, className }: ToolOutputViewProps) {
  const kind = classifyOutput(text);

  if (kind === "json") {
    const json = prettyJson(text);
    return (
      <div className={cx("tool-output", "tool-output--json", className)}>
        <div className="tool-output__bar">
          <span className="tool-output__kind">{labels.json}</span>
        </div>
        {highlightJson === undefined ? (
          <pre className="tool-output__code">{json}</pre>
        ) : (
          <pre className="tool-output__code hljs" dangerouslySetInnerHTML={{ __html: highlightJson(json) }} />
        )}
      </div>
    );
  }

  if (kind === "markdown") {
    return (
      <div className={cx("tool-output", "tool-output--markdown", className)}>
        {renderMarkdown === undefined ? <pre className="tool-output__doc">{text}</pre> : renderMarkdown(text)}
      </div>
    );
  }

  const lines = parseConsoleLines(text);
  const exitCode = exitCodeOf(text);
  return (
    <div className={cx("tool-output", "tool-output--console", className)}>
      <div className="tool-output__bar">
        <span className="tool-output__kind">{labels.console}</span>
        {exitCode !== undefined && (
          <span
            className={cx(
              "tool-output__exit",
              exitCode === 0 ? "tool-output__exit--ok" : "tool-output__exit--fail",
            )}
          >
            {labels.exitCode(exitCode)}
          </span>
        )}
      </div>
      <pre className="tool-output__console">
        {lines.map((line, index) => (
          <span
            key={index}
            className={cx("tool-output__line", `tool-output__line--${line.role}`)}
          >
            {line.segments.length > 0 ? (
              line.segments.map((segment, part) => (
                <span key={part} {...segmentProps(segment)}>
                  {segment.text}
                </span>
              ))
            ) : (
              "\u00a0"
            )}
          </span>
        ))}
      </pre>
    </div>
  );
}
