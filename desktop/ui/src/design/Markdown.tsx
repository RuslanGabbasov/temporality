import { memo } from "react";
import ReactMarkdown from "react-markdown";
import remarkBreaks from "remark-breaks";
import remarkGfm from "remark-gfm";

import { cx } from "./cx";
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
        }}
      >
        {content}
      </ReactMarkdown>
    </div>
  );
});

/** react-markdown передаёт служебное поле `node` в компоненты — в DOM оно не нужно. */
function omitNode<T extends { node?: unknown }>(props: T): Omit<T, "node"> {
  const { node: _node, ...rest } = props;
  return rest;
}
