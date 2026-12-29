/**
 * Выбор рабочего каталога с автодополнением (§4.2, §7.3 ТЗ next-ux-refactoring2).
 *
 * Набирать `/Users/ruslan/Projects/temporality` руками никто не станет — путь
 * должен подсказываться, как в оболочке или редакторе. Дополнение делает
 * машина (`complete_folder`), поэтому список показывает настоящее содержимое
 * каталогов, а не догадки интерфейса.
 *
 * Пустой ввод сразу показывает домашний каталог: человеку не нужно помнить,
 * с чего начинается путь.
 */

import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import type { FolderCandidate, FolderCompletion, RepositoryProbe } from "../../api/types";
import { Icon, cx } from "../../design";
import { useLocale } from "../../i18n";
import { completeFolder } from "../agent/folderComplete";
import { probeFolder } from "../environment/repos/api";

export interface FolderPickerProps {
  /** Уже выбранный путь, если он есть. */
  value?: string;
  /** Каталог выбран: путь абсолютный и существует. */
  onPick: (path: string) => void;
  /** Отмена выбора. */
  onCancel?: () => void;
  autoFocus?: boolean;
}

export function FolderPicker({ value, onPick, onCancel, autoFocus }: FolderPickerProps) {
  const { t } = useLocale();
  const [text, setText] = useState(value ?? "");
  const [completion, setCompletion] = useState<FolderCompletion | null>(null);
  const [highlight, setHighlight] = useState(0);
  const [probe, setProbe] = useState<RepositoryProbe | null>(null);
  const [error, setError] = useState<string | undefined>();
  const inputRef = useRef<HTMLInputElement | null>(null);

  useEffect(() => {
    if (autoFocus === true) inputRef.current?.focus();
  }, [autoFocus]);

  // Дополнение приходит с машины с задержкой, чтобы не дёргать её на каждую
  // букву. Пустой ввод — домашний каталог, поэтому подсказки видны сразу.
  useEffect(() => {
    let cancelled = false;
    const timer = globalThis.setTimeout(() => {
      void completeFolder(text.trim())
        .then((next) => {
          if (cancelled) return;
          setCompletion(next);
          setHighlight(0);
          setError(undefined);
        })
        .catch(() => {
          if (!cancelled) setCompletion(null);
        });
    }, 120);
    return () => {
      cancelled = true;
      globalThis.clearTimeout(timer);
    };
  }, [text]);

  const rows = useMemo(() => {
    if (completion === null) return [] as Array<{ key: string; label: string; sub: string; path: string; choose: boolean }>;
    const out: Array<{ key: string; label: string; sub: string; path: string; choose: boolean }> = [];
    const current = completion.current ?? undefined;
    // Первая строка — «выбрать то, что уже набрано»: единственный способ
    // закончить выбор, не углубляясь.
    if (current !== undefined && current !== null) {
      out.push({
        key: `choose:${current.path}`,
        // Строка действия отличается от строк каталогов: иначе «Выбрать X» и
        // «X» выглядят одинаково и человек не понимает, что произойдёт.
        label: `${t("folder.choose", { name: current.name })}`,
        sub: current.is_git ? `${current.display} · ${t("folder.gitRepo")}` : `${current.display} · ${t("folder.notGit")}`,
        path: current.path,
        choose: true,
      });
    }
    for (const candidate of completion.candidates) {
      out.push({
        key: candidate.path,
        label: `${candidate.name}/`,
        sub: candidate.is_git ? `${candidate.display} · git` : candidate.display,
        path: candidate.path,
        choose: false,
      });
    }
    return out;
  }, [completion, t]);

  const pick = useCallback(
    (path: string) => {
      // Проверяем каталог на машине: рабочая копия или просто папка — об этом
      // честно говорим, а не притворяемся, что всё в порядке.
      void probeFolder(path)
        .then((result) => {
          setProbe(result);
          if (!result.exists || !result.is_dir) {
            setError(t("folder.missing"));
            return;
          }
          onPick(result.path);
        })
        .catch(() => {
          // Проверка недоступна — путь всё равно можно выбрать, это решение
          // человека на его машине.
          onPick(path);
        });
    },
    [onPick, t],
  );

  const enter = useCallback(
    (row: { path: string; choose: boolean }) => {
      if (row.choose) {
        pick(row.path);
        return;
      }
      // Вход в каталог: дополнение продолжается, как в оболочке.
      setText(`${row.path}/`);
    },
    [pick],
  );

  return (
    <div className="folderpicker">
      <input
        ref={inputRef}
        className="folderpicker__input"
        value={text}
        placeholder={t("folder.placeholder")}
        aria-label={t("folder.label")}
        spellCheck={false}
        autoComplete="off"
        onChange={(event) => setText(event.target.value)}
        onKeyDown={(event) => {
          if (event.key === "ArrowDown") {
            event.preventDefault();
            setHighlight((prev) => (rows.length === 0 ? 0 : (prev + 1) % rows.length));
            return;
          }
          if (event.key === "ArrowUp") {
            event.preventDefault();
            setHighlight((prev) => (rows.length === 0 ? 0 : (prev - 1 + rows.length) % rows.length));
            return;
          }
          if (event.key === "Enter") {
            event.preventDefault();
            const row = rows[highlight];
            if (row !== undefined) enter(row);
            else if (text.trim() !== "") pick(text.trim());
            return;
          }
          if (event.key === "Escape" && onCancel !== undefined) {
            event.preventDefault();
            onCancel();
          }
        }}
      />

      {completion !== null && (
        <p className="folderpicker__base muted">{t("folder.base", { path: completion.base })}</p>
      )}

      {error !== undefined && <p className="folderpicker__error">{error}</p>}
      {probe !== null && !probe.is_git && (
        <p className="muted folderpicker__note">{t("folder.notGitNote")}</p>
      )}

      <ul className="folderpicker__list" role="listbox" aria-label={t("folder.label")}>
        {rows.map((row, index) => (
          <li key={row.key}>
            <button
              type="button"
              role="option"
              aria-selected={index === highlight}
              className={cx("folderpicker__row", index === highlight && "folderpicker__row--active")}
              onMouseEnter={() => setHighlight(index)}
              onClick={() => enter(row)}
            >
              <span className="folderpicker__name">
                {row.choose && <Icon name="check" size={14} />}
                {row.label}
              </span>
              <span className="folderpicker__sub muted">{row.sub}</span>
            </button>
          </li>
        ))}
        {rows.length === 0 && (
          <li className="folderpicker__empty">
            {text.trim() === "" ? (
              <span className="muted">{t("folder.empty")}</span>
            ) : (
              // Подсказок нет — это не тупик: путь можно выбрать как есть,
              // это решение человека на его машине.
              <button
                type="button"
                className="folderpicker__row folderpicker__row--active"
                onClick={() => pick(text.trim())}
              >
                <span className="folderpicker__name">{t("folder.useTyped", { path: text.trim() })}</span>
              </button>
            )}
          </li>
        )}
      </ul>

      <div className="folderpicker__actions">
        <button
          type="button"
          className="folderpicker__use"
          disabled={text.trim() === ""}
          onClick={() => pick(text.trim())}
        >
          {t("folder.useThis")}
        </button>
        {onCancel !== undefined && (
          <button type="button" className="folderpicker__cancel" onClick={onCancel}>
            {t("folder.cancel")}
          </button>
        )}
      </div>
    </div>
  );
}

export type { FolderCandidate };
