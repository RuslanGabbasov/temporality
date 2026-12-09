/**
 * Рендер тела документа: сегментация markdown / mermaid-диаграмм — та же
 * воронка, что делит тело артефакта на блоки (см. ./segments.ts). Живёт
 * здесь, «рядом» с логикой сегментации; стек отрисовки markdown у каждого
 * клиента свой (web — react-markdown) и инжектируется слотами Text/Mermaid.
 */

import type { ComponentType, HTMLAttributes, ReactNode, RefObject } from "react";
import { normalizeBlockquoteTable, splitMermaidSegments } from "./segments";

/** Таблица markdown в прокручиваемой обёртке (`artifact-table-wrap`): широкая
 *  таблица листается внутри блока, а не растягивает вёрстку и не выпирает
 *  поверх соседних колонок (outline, рейлы). Обёртку подставляют листовые
 *  рендеры markdown (web/desktop — react-markdown components.table).
 *  Пропсы — узкая структура (как OutlineIconProps): типы react/csstype у
 *  пакета и приложений живут в разных копиях, широкий тип ломает слот. */
export function MarkdownTable({ children, ...props }: { children?: ReactNode; className?: string }): ReactNode {
  return (
    <div className="artifact-table-wrap">
      <table {...(props as HTMLAttributes<HTMLTableElement>)}>{children}</table>
    </div>
  );
}

export interface MarkdownTextProps {
  content: string;
  project?: string;
  onFile?: (path: string) => void;
}

export interface MarkdownBodySlots {
  /** Рендер одного текстового сегмента (веб — стек react-markdown). */
  Text: ComponentType<MarkdownTextProps>;
  /** Mermaid-диаграмма сегмента (веб — MermaidDiagram). */
  Mermaid: ComponentType<{ chart: string }>;
}

/**
 * Тело markdown-документа: ```mermaid блоки становятся диаграммами, остальное
 * уходит в платформенный Text-рендер. Класс обёртки и ref — шов платформы:
 * web держит `markdown-body`, desktop — свой `markdown` (типографика и
 * якорные переходы клиентов).
 */
export function MarkdownBody({ content, project, onFile, slots, className = "markdown-body", rootRef }: {
  content: string;
  project?: string;
  onFile?: (path: string) => void;
  slots: MarkdownBodySlots;
  className?: string;
  rootRef?: RefObject<HTMLDivElement | null>;
}): ReactNode {
  const { Text, Mermaid } = slots;
  const normalized = normalizeBlockquoteTable(content);
  const segments = normalized.includes("```mermaid") ? splitMermaidSegments(normalized) : null;
  if (segments) {
    return <div className={className} ref={rootRef}>
      {segments.map((segment, index) => segment.kind === "mermaid"
        ? <Mermaid key={`m${index}`} chart={segment.chart} />
        : <Text key={`t${index}`} content={segment.text} onFile={onFile} project={project} />)}
    </div>;
  }
  return <div className={className} ref={rootRef}><Text content={normalized} onFile={onFile} project={project} /></div>;
}
