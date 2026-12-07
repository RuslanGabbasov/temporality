import { isValidElement, memo, type ReactNode } from "react";
import ReactMarkdown from "react-markdown";
import remarkBreaks from "remark-breaks";
import remarkGfm from "remark-gfm";

import { cx } from "./cx";
import { highlightCode, languageFromClassName } from "./highlight";
import "./markdown.css";

export interface MarkdownProps {
  content: string;
  className?: string;
}

/**
 * Рендер markdown-контента (ответы агентов, артефакты) — тот же стек, что и в
 * вебе: react-markdown + GFM (таблицы, списки задач) + переносы строк как в
 * чатах. Ссылки открываются во внешнем браузере; javascript: URL отбрасываются
 * встроенной защитой react-markdown.
 */
export const Markdown = memo(function Markdown({ content, className }: MarkdownProps) {
  return (
    <div className={cx("markdown", className)}>
      <ReactMarkdown
        remarkPlugins={[remarkGfm, remarkBreaks]}
        components={{
          a: (props) => <a {...omitNode(props)} target="_blank" rel="noreferrer" />,
          pre: (props) => <HighlightedPre {...omitNode(props)} />,
        }}
      >
        {content}
      </ReactMarkdown>
    </div>
  );
});

/** Блок кода с подсветкой синтаксиса (P1 просмотрщик). */
function HighlightedPre({ children, ...rest }: { children?: ReactNode }) {
  const language = languageFromClassName(codeClassName(children));
  const code = textOf(children);
  return (
    <pre {...rest}>
      <code
        className={language !== "" ? `language-${language}` : undefined}
        dangerouslySetInnerHTML={{ __html: highlightCode(code, language) }}
      />
    </pre>
  );
}

/** className вложенного <code> блока (language-xxx). */
function codeClassName(node: ReactNode): string {
  if (isValidElement(node)) {
    const props = node.props as { className?: string; children?: ReactNode };
    return props.className ?? codeClassName(props.children);
  }
  if (Array.isArray(node)) {
    for (const child of node) {
      const found = codeClassName(child);
      if (found !== "") return found;
    }
  }
  return "";
}

/** Текстовое содержимое дерева react-markdown (тело блока кода). */
function textOf(node: ReactNode): string {
  if (node === null || node === undefined || typeof node === "boolean") return "";
  if (typeof node === "string" || typeof node === "number") return String(node);
  if (Array.isArray(node)) return node.map(textOf).join("");
  if (isValidElement(node)) {
    return textOf((node.props as { children?: ReactNode }).children);
  }
  return "";
}

/** react-markdown передаёт служебное поле `node` в компоненты — в DOM оно не нужно. */
function omitNode<T extends { node?: unknown }>(props: T): Omit<T, "node"> {
  const { node: _node, ...rest } = props;
  return rest;
}
