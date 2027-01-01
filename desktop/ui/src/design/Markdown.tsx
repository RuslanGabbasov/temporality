import { createContext, isValidElement, memo, useContext, useMemo, useRef, type ReactNode } from "react";
import ReactMarkdown, { defaultUrlTransform } from "react-markdown";
import remarkBreaks from "remark-breaks";
import remarkGfm from "remark-gfm";

import {
  isInternalHref,
  parseArtifactRef,
  MarkdownBody,
  MarkdownTable,
  PresentationView,
  SlotsProvider,
  splitMarkdownBlocks,
  type MarkdownBodySlots,
  type MarkdownTextProps,
  type PresentationSlots,
} from "@temporality/ui-core";
import { cx } from "./cx";
import { highlightCode, languageFromClassName } from "./highlight";
import { MermaidDiagram } from "./MermaidDiagram";
import { WorkspaceImage } from "./workspaceImage";
import { parseFragmentRef, type FragmentRef } from "./fragmentRef";
import { parseStorageRef, type StorageRef } from "./storageRef";
import "./markdown.css";
// Presentation-блоки (```presentation fences в артефактах) рисуются общим
// рендерером ui-core; его разметка стилизуется через presentation.css — тот
// же подход, что у trace/preview.css.
import "@temporality/ui-core/presentation/presentation.css";

export interface MarkdownProps {
  content: string;
  className?: string;
  /**
   * Проект, чьё рабочее пространство обслуживает картинки /workspace/… в
   * контенте (артефакты знают его через задачу). Без него такие картинки
   * остаются сырыми путями — видимыми, но не загруженными.
   */
  project?: string;
  /** Ссылка на другой артефакт (`artifact:<id>`) — открыть его в приложении. */
  onArtifactRef?: (artifactId: string) => void;
  /**
   * Ссылка на фрагмент кода (`fragment:<путь>#L<строка>`) — открыть вкладку
   * изменений сразу на нужном месте. Так ответ агента ведёт от разговора к коду.
   */
  onFragmentRef?: (ref: FragmentRef) => void;
  /**
   * Ссылка на файл/папку серверного хранилища (`storage://<проект>/<область>/<путь>`)
   * — открыть браузер хранилища на этом месте: посмотреть или скачать.
   */
  onStorageRef?: (ref: StorageRef) => void;
}

// Окружение сегментов: общий MarkdownBody вызывает слоты Text/Mermaid без
// платформенных пропсов — корень для якорных переходов и обработчик ссылок
// на артефакты живут здесь (стабильные компоненты слотов, без перемонтирования).
interface MarkdownEnv {
  rootRef: React.RefObject<HTMLDivElement | null>;
  project?: string;
  onArtifactRef?: (artifactId: string) => void;
  onFragmentRef?: (ref: FragmentRef) => void;
  onStorageRef?: (ref: StorageRef) => void;
}

const MarkdownEnvContext = createContext<MarkdownEnv>({ rootRef: { current: null } });

/**
 * Рендер markdown-контента (ответы агентов, артефакты) — тот же стек, что и в
 * вебе: react-markdown + GFM (таблицы, списки задач) + переносы строк как в
 * чатах. Сегментация markdown/mermaid — общая логика ui-core (MarkdownBody,
 * эталон — веб): ```mermaid блоки рисуются диаграммами; ссылки `artifact:<id>`
 * открывают связанный артефакт в приложении (§6.2/§6.7), якорные `#раздел` —
 * прокручивают к разделу. Внешние ссылки открываются в браузере; javascript:
 * URL отбрасываются встроенной защитой react-markdown.
 */
export const Markdown = memo(function Markdown({ content, className, project, onArtifactRef, onFragmentRef, onStorageRef }: MarkdownProps) {
  const rootRef = useRef<HTMLDivElement | null>(null);
  const env = useMemo<MarkdownEnv>(
    () => ({ rootRef, project, onArtifactRef, onFragmentRef, onStorageRef }),
    [project, onArtifactRef, onFragmentRef, onStorageRef],
  );
  // Presentation-блоки режутся до MarkdownBody (тот умеет только mermaid):
  // невалидный fence парсер оставляет прозой — ничего не исчезает. Когда
  // презентаций нет (обычный случай), DOM не меняется вовсе.
  const blocks = useMemo(() => splitMarkdownBlocks(content), [content]);
  const segmented = blocks.some((block) => block.kind === "presentation");
  return (
    <MarkdownEnvContext.Provider value={env}>
      {segmented ? (
        <SlotsProvider components={PRESENTATION_SLOTS}>
          {/* Обёртка без класса .markdown: селекторы `.markdown h1` и т.п.
              перебивали типографику presentation.css (см. markdown.css). */}
          <div className={cx("markdown-blocks", className)} ref={rootRef}>
            {blocks.map((block, index) =>
              block.kind === "presentation" ? (
                // project обслуживает картинки /workspace/… внутри IR
                // (image/image-gallery и вложенный markdown).
                <PresentationView key={block.id} document={block.ir} project={project} />
              ) : (
                // Проза — вложенным .markdown: вертикальный ритм
                // (`.markdown > * + *`) и типографика сохраняются.
                <MarkdownBody key={`md-${index}`} content={block.text} slots={MARKDOWN_SLOTS} className="markdown" />
              ),
            )}
          </div>
        </SlotsProvider>
      ) : (
        <MarkdownBody content={content} slots={MARKDOWN_SLOTS} className={cx("markdown", className)} rootRef={rootRef} />
      )}
    </MarkdownEnvContext.Provider>
  );
});

const MARKDOWN_SLOTS: MarkdownBodySlots = { Text: MarkdownSegment, Mermaid: MermaidDiagram };

/** Слоты платформы для презентаций ui-core: диаграммы рисуются десктопным
 *  MermaidDiagram (иначе IR-диаграммы упадут в сырой код), вложенный markdown —
 *  тем же <Markdown>, картинки /workspace/… — через хранилище ядра. Слоты
 *  объявлены после Markdown: замыкание живёт рендером. */
const PRESENTATION_SLOTS: PresentationSlots = {
  // project пробрасывается дальше: вложенный markdown тоже может нести
  // картинки /workspace/… (ui-core передаёт его в оба слота).
  Markdown: ({ content, project }) => <Markdown content={content} project={project} />,
  Mermaid: MermaidDiagram,
  Image: ({ src, alt, project }) => <WorkspaceImage src={src} alt={alt} project={project} />,
};

function MarkdownSegment({ content }: MarkdownTextProps) {
  const { rootRef, project, onArtifactRef, onFragmentRef, onStorageRef } = useContext(MarkdownEnvContext);
  return (
    <ReactMarkdown
      remarkPlugins={[remarkGfm, remarkBreaks]}
      // Свои схемы ссылок react-markdown по умолчанию вырезает: он пропускает
      // только http, https, mailto и подобные. artifact:, fragment: и storage:
      // — наши, и их нужно вернуть как есть, иначе ссылка на фрагмент кода
      // исчезает ещё до отрисовки.
      urlTransform={(url) =>
        parseArtifactRef(url) !== null || parseFragmentRef(url) !== null || parseStorageRef(url) !== null
          ? url
          : defaultUrlTransform(url)
      }
      components={{
        a: (props) => {
          const { href, children, ...rest } = omitNode(props) as {
            href?: string;
            children?: ReactNode;
          } & Record<string, unknown>;
          const artifactId = parseArtifactRef(href);
          if (artifactId !== null) {
            return (
              <a
                href={href}
                {...rest}
                onClick={(event) => {
                  event.preventDefault();
                  onArtifactRef?.(artifactId);
                }}
              >
                {children}
              </a>
            );
          }
          const fragment = parseFragmentRef(href);
          if (fragment !== null) {
            // Фрагмент кода, над которым работал агент: небольшой подсвеченный
            // кусочек прямо в тексте, по клику — открыть его в изменениях.
            return (
              <a
                href={href}
                {...rest}
                className={cx("fragment-link", (rest as { className?: string }).className)}
                onClick={(event) => {
                  event.preventDefault();
                  onFragmentRef?.(fragment);
                }}
              >
                {children}
              </a>
            );
          }
          const storage = parseStorageRef(href);
          if (storage !== null) {
            // Файл или папка в хранилище песочницы: по клику открывается
            // браузер хранилища на этом месте — посмотреть или скачать.
            return (
              <a
                href={href}
                {...rest}
                className={cx("storage-link", (rest as { className?: string }).className)}
                onClick={(event) => {
                  event.preventDefault();
                  onStorageRef?.(storage);
                }}
              >
                {children}
              </a>
            );
          }
          if (isInternalHref(href)) {
            return (
              <a
                href={href}
                {...rest}
                onClick={(event) => {
                  event.preventDefault();
                  scrollToHeading(rootRef.current, (href ?? "").slice(1));
                }}
              >
                {children}
              </a>
            );
          }
          return (
            <a href={href} target="_blank" rel="noreferrer" {...rest}>
              {children}
            </a>
          );
        },
        pre: (props) => <HighlightedPre {...omitNode(props)} />,
        // Широкие таблицы листаются внутри общей обёртки (artifact-table-wrap),
        // а не выпирают из тела документа поверх outline (общий MarkdownTable).
        table: (props) => <MarkdownTable {...omitNode(props)} />,
        // Картинки из рабочего пространства (/workspace/… и файл-URL веба)
        // читаются через ядро с авторизацией; внешние — как есть.
        img: (props) => <WorkspaceImage {...omitNode(props as { node?: unknown })} project={project} />,
      }}
    >
      {content}
    </ReactMarkdown>
  );
}

/** Внутридокументальный переход: заголовкам якоря проставляет DocumentOutline. */
function scrollToHeading(root: HTMLDivElement | null, id: string): void {
  if (root === null || id === "") return;
  for (const el of Array.from(root.querySelectorAll("h1, h2, h3, h4, h5, h6"))) {
    if ((el as HTMLElement).id === id) {
      el.scrollIntoView({ behavior: "smooth", block: "start" });
      return;
    }
  }
}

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
