/**
 * Содержательное сравнение версий (§6.6 плана UX): документы сравниваются
 * блоками смысла (заголовки, абзацы, списки, таблицы, код), а не сырыми
 * строками — перенос абзаца читается как одно изменение, а не пятьдесят.
 * Логика — общая (ui-core, эталон — RichDiff веба); здесь визуализация на
 * дизайн-токенах приложения.
 */

import { useMemo, useState, type ReactNode } from "react";

import { diffMarkdown, diffText, type DiffRow, type MarkdownDiff, type WordChange } from "@temporality/ui-core";
import { Markdown, cx } from "../design";
import { useLocale } from "../i18n";

// Стратегии делят модель результата и UI; исходные форматы хранят текст дословно.
type DiffFormat = "markdown" | "text";

interface DiffStrategy {
  compare: (oldText: string, newText: string) => MarkdownDiff;
  Content: (props: { content: string }) => ReactNode;
}

const strategies: Record<DiffFormat, DiffStrategy> = {
  markdown: { compare: diffMarkdown, Content: Markdown },
  text: { compare: diffText, Content: SourceText },
};

function SourceText({ content }: { content: string }) {
  return (
    <pre className="rich-diff__source">
      <code>{content}</code>
    </pre>
  );
}

function WordStrip({ changes, source }: { changes: WordChange[]; source: boolean }) {
  return (
    <p className={cx("rich-diff__words", source && "rich-diff__words--source")}>
      {changes.map((change, i) => {
        if (change.op === "add") {
          return (
            <span key={i} className="rich-diff__word rich-diff__word--add">
              {change.text}
            </span>
          );
        }
        if (change.op === "del") {
          return (
            <span key={i} className="rich-diff__word rich-diff__word--del">
              {change.text}
            </span>
          );
        }
        return (
          <span key={i} className="rich-diff__word rich-diff__word--same">
            {change.text}
          </span>
        );
      })}
    </p>
  );
}

function BlockPanel({
  label,
  text,
  tone,
  format,
}: {
  label: string;
  text: string;
  tone: "add" | "del" | "plain";
  format: DiffFormat;
}) {
  const Content = strategies[format].Content;
  return (
    <div className={cx("rich-diff__panel", `rich-diff__panel--${tone}`)}>
      <div className="rich-diff__panel-label">{label}</div>
      <div className="rich-diff__panel-body">
        <Content content={text} />
      </div>
    </div>
  );
}

export interface RichDiffProps {
  oldText: string;
  newText: string;
  oldLabel?: string;
  newLabel?: string;
  /** Структурированные тексты сравниваются дословно, сохраняя регистр и отступы. */
  format?: DiffFormat;
  title?: string;
}

export function RichDiff({ oldText, newText, oldLabel, newLabel, title, format = "markdown" }: RichDiffProps) {
  const { t } = useLocale();
  const { compare, Content } = strategies[format];
  const diff = useMemo(() => compare(oldText ?? "", newText ?? ""), [compare, oldText, newText]);
  const [showSame, setShowSame] = useState(false);

  const beforeLabel = oldLabel ?? t("agents.diffBefore");
  const afterLabel = newLabel ?? t("agents.diffAfter");

  const rendered: ReactNode[] = [];
  let sameRun: DiffRow[] = [];
  const flushSame = () => {
    if (sameRun.length === 0) return;
    const run = sameRun;
    sameRun = [];
    rendered.push(
      <div key={`same-${rendered.length}`} className="rich-diff__same">
        <button type="button" className="rich-diff__same-toggle" onClick={() => setShowSame((value) => !value)}>
          {showSame ? "▴" : "▾"} {t("agents.diffSameN", { count: run.length })}
        </button>
        {showSame && (
          <div className="rich-diff__same-body">
            {run.map((row, i) => (
              <div key={i} className="rich-diff__panel rich-diff__panel--plain">
                <div className="rich-diff__panel-body">
                  <Content content={(row.newBlock ?? row.oldBlock)?.text ?? ""} />
                </div>
              </div>
            ))}
          </div>
        )}
      </div>,
    );
  };

  diff.rows.forEach((row, index) => {
    if (row.kind === "same") {
      sameRun.push(row);
      return;
    }
    flushSame();
    if (row.kind === "modified") {
      rendered.push(
        <div key={index} className="rich-diff__row">
          <div className="rich-diff__pair">
            <BlockPanel format={format} label={`${t("agents.diffBefore")} · ${beforeLabel}`} text={row.oldBlock?.text ?? ""} tone="del" />
            <BlockPanel format={format} label={`${t("agents.diffAfter")} · ${afterLabel}`} text={row.newBlock?.text ?? ""} tone="add" />
          </div>
          {row.changes && (
            <>
              <div className="rich-diff__what">{t("agents.diffWhatChanged")}:</div>
              <WordStrip changes={row.changes} source={format !== "markdown"} />
            </>
          )}
        </div>,
      );
    } else if (row.kind === "added") {
      rendered.push(
        <div key={index} className="rich-diff__row">
          <BlockPanel format={format} label={`+ ${t("agents.diffAdded")}`} text={row.newBlock?.text ?? ""} tone="add" />
        </div>,
      );
    } else {
      rendered.push(
        <div key={index} className="rich-diff__row">
          <BlockPanel format={format} label={`− ${t("agents.diffRemoved")}`} text={row.oldBlock?.text ?? ""} tone="del" />
        </div>,
      );
    }
  });
  flushSame();

  return (
    <div className="rich-diff">
      <div className="rich-diff__head">
        <strong>{title ?? t("agents.diffWhatChanged")}</strong>
        <span className="rich-diff__count rich-diff__count--add">
          +{diff.counts.added} {t("agents.diffAdded")}
        </span>
        <span className="rich-diff__count rich-diff__count--mod">
          ~{diff.counts.modified} {t("agents.diffModified")}
        </span>
        <span className="rich-diff__count rich-diff__count--del">
          −{diff.counts.removed} {t("agents.diffRemoved")}
        </span>
        <span className="rich-diff__count">
          {diff.counts.same} {t("agents.diffSame")}
        </span>
      </div>
      {diff.counts.added + diff.counts.removed + diff.counts.modified === 0 && <div>{t("agents.diffNoChanges")}</div>}
      {rendered}
    </div>
  );
}
