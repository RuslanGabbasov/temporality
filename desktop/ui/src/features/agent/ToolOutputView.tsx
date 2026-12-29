/**
 * Показ вызова инструмента в трассе (§8.2 ТЗ worksessions.md) — тонкая
 * обёртка над общим рендером `@temporality/ui-core`: разбор тела (JSON,
 * документ, консоль с ANSI-цветами) и сам рендер общие с вебом, чтобы строка
 * трейса читалась одинаково хорошо в обоих клиентах (web-desktop-parity).
 *
 * Десктоп сюда приносит своё: подсветку highlight.js, свой markdown-стек и
 * подписи на языке интерфейса. Стили тоже общие
 * (`@temporality/ui-core/trace/toolOutput.css`) — тема десктопа красит их
 * своими токенами `--color-*`.
 */

import { ToolOutputView } from "@temporality/ui-core";
import "@temporality/ui-core/trace/toolOutput.css";

import { highlightCode } from "../../design/highlight";
import { Markdown } from "../../design/Markdown";
import { useLocale } from "../../i18n";

export interface ToolOutputProps {
  /** Что вывел инструмент. */
  text: string;
}

export function ToolOutput({ text }: ToolOutputProps) {
  const { t } = useLocale();
  return (
    <ToolOutputView
      text={text}
      labels={{
        console: t("agents.runs.consoleOutput"),
        exitCode: (code) => t("agents.runs.exitCode", { code }),
        // «JSON» — техническая метка, как и раньше: не переводится.
        json: "JSON",
      }}
      // Подсветка синтаксиса — тот же highlight.js, что и в блоках кода
      // ответов агента: цвета берутся из темы.
      highlightJson={(json) => highlightCode(json, "json")}
      // Документ рисует десктопный Markdown (react-markdown + GFM).
      renderMarkdown={(content) => <Markdown content={content} className="tool-output__markdown" />}
    />
  );
}
