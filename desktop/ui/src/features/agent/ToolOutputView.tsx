/**
 * Показ вызова инструмента в трассе (§8.2 ТЗ worksessions.md).
 *
 * Тело вызова — это ответ консоли, JSON или документ. Показывается так, как
 * это читается: JSON с отступами и подсветкой, консоль с поддержкой ANSI-цветов
 * и статусом выхода, документ — разметкой. Одно и то же серым текстом человек
 * разбирает глазами по символу.
 */

import { useMemo } from "react";

import { cx } from "../../design";
import { highlightCode } from "../../design/highlight";
import { Markdown } from "../../design/Markdown";
import { useLocale } from "../../i18n";
import {
  classifyOutput,
  exitCodeOf,
  parseConsoleOutput,
  prettyJson,
  type AnsiColor,
} from "./toolOutput";

export interface ToolOutputProps {
  /** Что вывел инструмент. */
  text: string;
  /** Подсветка уже применена вызывающим (markdown-ответ модели). */
  markdown?: boolean;
}

export function ToolOutput({ text, markdown = false }: ToolOutputProps) {
  const { t } = useLocale();
  const kind = useMemo(() => (markdown ? "markdown" : classifyOutput(text)), [text, markdown]);
  const lines = useMemo(() => (kind === "console" ? parseConsoleOutput(text) : []), [text, kind]);
  const exitCode = useMemo(() => (kind === "console" ? exitCodeOf(text) : undefined), [text, kind]);
  const json = useMemo(() => (kind === "json" ? prettyJson(text) : ""), [text, kind]);
  const highlighted = useMemo(() => (kind === "json" ? highlightCode(json, "json") : ""), [json, kind]);

  if (kind === "json") {
    return (
      <div className="tool-output tool-output--json">
        <div className="tool-output__bar">
          <span className="tool-output__kind">JSON</span>
        </div>
        {/* Подсветка синтаксиса — тот же highlight.js, что и в блоках кода
            ответов агента: цвета берутся из темы. */}
        <pre className="tool-output__code hljs" dangerouslySetInnerHTML={{ __html: highlighted }} />
      </div>
    );
  }

  if (kind === "markdown") {
    return (
      <div className="tool-output tool-output--markdown">
        <Markdown content={text} className="tool-output__markdown" />
      </div>
    );
  }

  return (
    <div className="tool-output tool-output--console">
      <div className="tool-output__bar">
        <span className="tool-output__kind">{t("agents.runs.consoleOutput")}</span>
        {exitCode !== undefined && (
          <span className={cx("tool-output__exit", exitCode === 0 ? "tool-output__exit--ok" : "tool-output__exit--fail")}>
            {t("agents.runs.exitCode", { code: exitCode })}
          </span>
        )}
      </div>
      <pre className="tool-output__console">
        {lines.map((line, index) => (
          <span
            key={index}
            className={cx("tool-output__line", `tool-output__line--${line.role}`, line.bold === true && "tool-output__line--bold")}
            data-color={line.color === undefined ? undefined : ansiClass(line.color)}
          >
            {line.text === "" ? "\u00a0" : line.text}
          </span>
        ))}
      </pre>
    </div>
  );
}

/** Цвет из ANSI-последовательности — классом, а не инлайном: тема одна. */
function ansiClass(color: AnsiColor): string {
  return `ansi-${color}`;
}
