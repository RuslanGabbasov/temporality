/**
 * Интерактивный терминал рабочего места (§8.4 ТЗ next-ux-refactoring2).
 *
 * Настоящий PTY с оболочкой человека: ввод, вывод, размер окна, закрытие.
 * Терминал принадлежит рабочей сессии — переключение сессий его не закрывает, а
 * возвращение показывает хвост работы, а не пустой экран.
 *
 * Ничего не запускается само (§8.4 «не запускать процессы автоматически»):
 * терминал появляется только по нажатию человека.
 */

import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { Button, Icon, cx, currentTheme } from "../../design";
import { useLocale } from "../../i18n";
import {
  TERMINAL_DATA_EVENT,
  closeTerminal,
  listTerminals,
  openTerminal,
  resizeTerminal,
  writeTerminal,
  type TerminalInfo,
} from "../../api/terminal";
import { parseAnsi, type TerminalSpan } from "./ansi";
import { readableOn, type AnsiTheme } from "./ansiPalette";
import { subscribeTerminalData } from "./terminalEvents";

export interface TerminalPaneProps {
  sessionId: string;
  /** Рабочий каталог сессии: в нём открывается новый терминал. */
  folder?: string;
}

const COLS = 100;
const ROWS = 28;

export function TerminalPane({ sessionId, folder }: TerminalPaneProps) {
  const { t } = useLocale();
  const [terminals, setTerminals] = useState<TerminalInfo[]>([]);
  const [activeId, setActiveId] = useState<string | undefined>();
  const [output, setOutput] = useState<Record<string, string>>({});
  const [input, setInput] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | undefined>();
  const outputRef = useRef<HTMLDivElement | null>(null);
  const inputRef = useRef<HTMLInputElement | null>(null);
  const termRef = useRef<HTMLDivElement | null>(null);

  // Терминалы этой сессии. Чужие не запрашиваются и не закрываются (§8.4).
  const reload = useCallback(async () => {
    try {
      const list = await listTerminals(sessionId);
      setTerminals(list);
      setOutput((prev) => {
        const next = { ...prev };
        for (const item of list) if (next[item.id] === undefined) next[item.id] = item.scrollback;
        return next;
      });
      setActiveId((prev) => (prev !== undefined && list.some((item) => item.id === prev) ? prev : list[0]?.id));
      setError(undefined);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }, [sessionId]);

  useEffect(() => {
    // Сессия сменилась — прежние терминалы убираются сразу, а не когда придёт
    // ответ реестра. Иначе рабочее место показывает терминалы чужой сессии
    // (§8.4 «не смешивать процессы разных сессий»).
    setTerminals([]);
    setActiveId(undefined);
    setOutput({});
    setInput("");
    void reload();
  }, [reload]);

  // Вывод приходит событием приложения и дописывается в свою вкладку.
  useEffect(
    () =>
      subscribeTerminalData((chunk) => {
        setOutput((prev) => ({ ...prev, [chunk.terminal_id]: (prev[chunk.terminal_id] ?? "") + chunk.chunk }));
        if (chunk.chunk === "") {
          // Процесс завершился — состояние читается из реестра, а не гадается.
          void reload();
        }
      }),
    [reload],
  );

  const active = terminals.find((item) => item.id === activeId);

  // Размер окна — настоящему PTY: изменилось окно приложения, должен
  // измениться и терминал, иначе перенос строк и приглашение поедут.
  useEffect(() => {
    const node = termRef.current;
    if (node === null || active === undefined) return;
    const report = (): void => {
      const cols = Math.max(20, Math.floor(node.clientWidth / 7.8));
      const rows = Math.max(4, Math.floor(node.clientHeight / 19));
      void resizeTerminal(active.id, cols, rows).catch(() => undefined);
    };
    report();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(report);
    observer.observe(node);
    return () => observer.disconnect();
  }, [active?.id]);
  // Палитра терминала следует теме приложения: в тёмной и светлой расцветка
  // вывода разная, иначе часть цветов не читается.
  const [theme, setTheme] = useState<AnsiTheme>(() => (currentTheme() === "dark" ? "dark" : "light"));
  useEffect(() => {
    if (typeof MutationObserver === "undefined") return;
    const observer = new MutationObserver(() => setTheme(currentTheme() === "dark" ? "dark" : "light"));
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
    return () => observer.disconnect();
  }, []);
  const lines = useMemo(
    () => parseAnsi(activeId === undefined ? "" : (output[activeId] ?? ""), theme),
    [activeId, output, theme],
  );

  useEffect(() => {
    const node = outputRef.current;
    if (node !== null) node.scrollTop = node.scrollHeight;
  }, [lines.length]);

  const open = useCallback(async () => {
    if (folder === undefined || folder === "" || busy) return;
    setBusy(true);
    try {
      const info = await openTerminal({ sessionId, path: folder, cols: COLS, rows: ROWS });
      setTerminals((prev) => [...prev, info]);
      setActiveId(info.id);
      setOutput((prev) => ({ ...prev, [info.id]: info.scrollback }));
      setError(undefined);
      inputRef.current?.focus();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }, [folder, busy, sessionId]);

  const send = useCallback(async () => {
    if (active === undefined || input === "") return;
    const data = `${input}\n`;
    setInput("");
    try {
      await writeTerminal(active.id, data);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }, [active, input]);

  const close = useCallback(
    async (terminalId: string) => {
      try {
        await closeTerminal(terminalId);
      } catch {
        // Терминал мог закрыться сам — список ниже перечитается.
      }
      await reload();
    },
    [reload],
  );

  if (folder === undefined || folder === "") {
    return <p className="muted">{t("terminals.noFolderHint")}</p>;
  }

  return (
    <div className="term" ref={termRef}>
      <div className="term__bar">
        <div className="term__tabs">
          {terminals.map((item, index) => (
            <span key={item.id} className={cx("term__tab", item.id === activeId && "term__tab--active")}>
              <button type="button" className="term__tab-name" onClick={() => setActiveId(item.id)}>
                {t("terminals.shellTab", { index: index + 1 })}
                {!item.alive && <span className="term__tab-state">{t("terminals.exited")}</span>}
              </button>
              <button
                type="button"
                className="term__tab-close"
                aria-label={t("terminals.closeTab")}
                onClick={() => void close(item.id)}
              >
                <Icon name="close" size={13} />
              </button>
            </span>
          ))}
        </div>
        <Button variant="secondary" size="sm" disabled={busy} onClick={() => void open()}>
          {t("terminals.newTerminal")}
        </Button>
      </div>

      {error !== undefined && <div className="error-banner">{error}</div>}

      {active === undefined ? (
        <div className="term__empty">
          <p className="muted">{t("terminals.empty")}</p>
        </div>
      ) : (
        <>
          <div className="term__output" ref={outputRef} role="log" aria-live="polite">
            {lines.map((line, index) => (
              <div key={index} className="term__line">
                {line.spans.length === 0 ? (
                  " "
                ) : (
                  line.spans.map((span, spanIndex) => (
                    <span key={spanIndex} style={spanStyle(span)}>
                      {span.text}
                    </span>
                  ))
                )}
              </div>
            ))}
          </div>
          <form
            className="term__input-row"
            onSubmit={(event) => {
              event.preventDefault();
              void send();
            }}
          >
            <span className="term__prompt" aria-hidden="true">
              $
            </span>
            <input
              ref={inputRef}
              className="term__input"
              value={input}
              disabled={!active.alive}
              placeholder={active.alive ? t("terminals.inputPlaceholder") : t("terminals.exited")}
              aria-label={t("terminals.inputLabel")}
              onChange={(event) => setInput(event.target.value)}
              onKeyDown={(event) => {
                // Ctrl+C прерывает текущую команду, а не закрывает терминал.
                if (event.ctrlKey && event.key.toLowerCase() === "c") {
                  event.preventDefault();
                  void writeTerminal(active.id, "");
                }
              }}
            />
          </form>
        </>
      )}
    </div>
  );
}

export { TERMINAL_DATA_EVENT, resizeTerminal };

/**
 * Оформление фрагмента вывода.
 *
 * Цвета приходят данными из самой палитры терминала, поэтому здесь inline-стиль,
 * а не классы: 256-цветный режим и truecolor нельзя выразить таблицей классов.
 * Инверсия (SGR 7) меняет местами цвет текста и фона — так выделяют найденное
 * в `rg` и подсвечивают курсор.
 */
function spanStyle(span: TerminalSpan): React.CSSProperties {
  const background = span.inverse === true ? span.color : span.background;
  const explicit = span.inverse === true ? span.background : span.color;
  // Фон задан, а цвет текста — нет: подбираем контрастный, иначе в тёмной теме
  // светлый текст ложится на светлый фон (так красят `rg` и подсветка поиска).
  const color = explicit ?? (background !== undefined ? readableOn(background) : undefined);
  return {
    ...(color !== undefined ? { color } : {}),
    ...(background !== undefined ? { backgroundColor: background } : {}),
    ...(span.bold === true ? { fontWeight: 600 } : {}),
    ...(span.dim === true ? { opacity: 0.65 } : {}),
    ...(span.italic === true ? { fontStyle: "italic" } : {}),
    ...(span.underline === true ? { textDecoration: "underline" } : {}),
    ...(span.strike === true ? { textDecoration: "line-through" } : {}),
  };
}
