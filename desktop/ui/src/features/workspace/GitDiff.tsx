/**
 * Показ diff рабочей копии (§8.3 ТЗ next-ux-refactoring2).
 *
 * Diff приходит от `checkout_diff` в формате git unified. Он разбирается на
 * строки с номерами и подсветкой добавленного/удалённого — ровно так, как это
 * выглядит в рабочем месте разработчика, без попытки превратиться в IDE или
 * полноценный Git-клиент.
 */

import { useMemo } from "react";

import { cx } from "../../design";

export interface GitDiffProps {
  diff: string;
}

interface DiffLine {
  kind: "context" | "add" | "del" | "hunk" | "meta";
  text: string;
  oldNumber?: number;
  newNumber?: number;
}

/** Разбор unified diff в строки с номерами. Чистая функция — тестируется. */
export function parseUnifiedDiff(diff: string): DiffLine[] {
  // Хвостовая пустая строка — особенность вывода git, а не изменение.
  const lines = diff.replace(/\n+$/, "").split("\n");
  const out: DiffLine[] = [];
  let oldNumber = 0;
  let newNumber = 0;
  for (const raw of lines) {
    if (raw.startsWith("@@")) {
      const match = /@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/.exec(raw);
      oldNumber = match !== null ? Number(match[1]) : 0;
      newNumber = match !== null ? Number(match[2]) : 0;
      out.push({ kind: "hunk", text: raw });
      continue;
    }
    if (
      raw.startsWith("diff ") ||
      raw.startsWith("index ") ||
      raw.startsWith("--- ") ||
      raw.startsWith("+++ ") ||
      raw.startsWith("new file") ||
      raw.startsWith("deleted file")
    ) {
      out.push({ kind: "meta", text: raw });
      continue;
    }
    if (raw.startsWith("+")) {
      out.push({ kind: "add", text: raw.slice(1), newNumber });
      newNumber += 1;
      continue;
    }
    if (raw.startsWith("-")) {
      out.push({ kind: "del", text: raw.slice(1), oldNumber });
      oldNumber += 1;
      continue;
    }
    if (raw.startsWith("\\")) continue;
    if (raw === "") {
      // Пустая строка в конце дампа не несёт номеров и не рисуется.
      continue;
    }
    out.push({ kind: "context", text: raw.startsWith(" ") ? raw.slice(1) : raw, oldNumber, newNumber });
    oldNumber += 1;
    newNumber += 1;
  }
  return out;
}

export function GitDiff({ diff }: GitDiffProps) {
  const lines = useMemo(() => parseUnifiedDiff(diff), [diff]);
  return (
    <div className="gitdiff" role="table">
      {lines.map((line, index) => {
        if (line.kind === "meta") return null;
        if (line.kind === "hunk") {
          return (
            <div key={index} className="gitdiff__hunk">
              {line.text}
            </div>
          );
        }
        return (
          <div
            key={index}
            className={cx("gitdiff__line", `gitdiff__line--${line.kind}`)}
            // Номер строки в файле: по нему переход из чата открывает diff
            // сразу на нужном месте, а не в начале.
            data-line={line.newNumber ?? line.oldNumber ?? undefined}
            role="row"
          >
            <span className="gitdiff__num gitdiff__num--old">{line.oldNumber ?? ""}</span>
            <span className="gitdiff__num gitdiff__num--new">{line.newNumber ?? ""}</span>
            <span className="gitdiff__sign" aria-hidden="true">
              {line.kind === "add" ? "+" : line.kind === "del" ? "-" : ""}
            </span>
            <span className="gitdiff__text">{line.text}</span>
          </div>
        );
      })}
    </div>
  );
}
