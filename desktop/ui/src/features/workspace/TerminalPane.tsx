/**
 * Интерактивный терминал рабочего места (§8.4 ТЗ next-ux-refactoring2).
 *
 * Настоящий эмулятор терминала, а не поле ввода с отдельной кнопкой «отправить».
 * Прежняя версия была однострочной строкой: она дописывала перевод строки и
 * отправляла текст, поэтому Tab и стрелки никогда не доходили до оболочки — ни
 * дополнения имён, ни истории команд, ни vim/less. Пользоваться этим было
 * невозможно.
 *
 * Теперь здесь wterm (https://wterm.dev) — эмулятор терминала для веба. Он
 * перехватывает нажатия клавиш целиком и отдаёт их в PTY как есть (включая Tab,
 * стрелки, Ctrl+C, Escape-последовательности), а вывод оболочки разбирает сам:
 * цвета, курсор, перерисовку строк, альтернативный экран, прокрутку. Наш PTY
 * в Rust остаётся прежним — поменялась только часть, которая рисует и вводит.
 *
 * Терминал принадлежит рабочей сессии: вкладки, закрытие, восстановление хвоста
 * при возврате. Переключение сессий ничего не закрывает.
 */

import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { Terminal, useTerminal } from "@wterm/react";
import "@wterm/react/css";

import { Button, Icon, cx, currentTheme } from "../../design";
import { useLocale } from "../../i18n";
import {
  closeTerminal,
  listTerminals,
  openTerminal,
  resizeTerminal,
  writeTerminal,
  type TerminalInfo,
} from "../../api/terminal";
import { subscribeTerminalData } from "./terminalEvents";

export interface TerminalPaneProps {
  sessionId: string;
  /** Рабочий каталог сессии: в нём открывается новый терминал. */
  folder?: string;
}

/** Начальная сетка до того, как эмулятор измерит контейнер. */
const COLS = 100;
const ROWS = 28;

export function TerminalPane({ sessionId, folder }: TerminalPaneProps) {
  const { t } = useLocale();
  const [terminals, setTerminals] = useState<TerminalInfo[]>([]);
  const [activeId, setActiveId] = useState<string | undefined>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | undefined>();
  const [appTheme, setAppTheme] = useState<"light" | "dark">(() => (currentTheme() === "dark" ? "dark" : "light"));

  // Вывод терминалов, которые сейчас не на экране: эмулятор один, а вкладок
  // может быть несколько. Вернувшись во вкладку, человек видит свою работу, а
  // не пустой экран.
  const pendingOutput = useRef<Record<string, string>>({});
  const activeIdRef = useRef<string | undefined>(undefined);
  activeIdRef.current = activeId;

  const { ref, write, focus } = useTerminal();
  const readyRef = useRef(false);

  const reload = useCallback(async () => {
    try {
      const list = await listTerminals(sessionId);
      setTerminals(list);
      setActiveId((prev) => (prev !== undefined && list.some((item) => item.id === prev) ? prev : list[0]?.id));
      setError(undefined);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }, [sessionId]);

  useEffect(() => {
    // Сессия сменилась — прежние терминалы убираются сразу, а не когда придёт
    // ответ реестра. Иначе рабочее место показывает терминалы чужой сессии.
    setTerminals([]);
    setActiveId(undefined);
    pendingOutput.current = {};
    readyRef.current = false;
    void reload();
  }, [reload]);

  // Вывод приходит событием приложения и уходит в эмулятор.
  useEffect(
    () =>
      subscribeTerminalData((chunk) => {
        if (chunk.chunk === "") {
          // Процесс завершился — состояние читается из реестра, а не гадается.
          void reload();
          return;
        }
        pendingOutput.current[chunk.terminal_id] = (pendingOutput.current[chunk.terminal_id] ?? "") + chunk.chunk;
        // В эмулятор пишем только то, что принадлежит открытой вкладке:
        // вывод чужого процесса в чужой сессии показывать нельзя (§8.4).
        if (activeIdRef.current === chunk.terminal_id && readyRef.current) {
          write(chunk.chunk);
          pendingOutput.current[chunk.terminal_id] = "";
        }
      }),
    [reload, write],
  );

  // Тема приложения меняется — эмулятор перекрашивается вместе с ней.
  useEffect(() => {
    if (typeof MutationObserver === "undefined") return;
    const observer = new MutationObserver(() => setAppTheme(currentTheme() === "dark" ? "dark" : "light"));
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
    return () => observer.disconnect();
  }, []);

  const active = terminals.find((item) => item.id === activeId);

  // Переключились на другую вкладку — показываем её накопленный вывод.
  useEffect(() => {
    if (activeId === undefined || !readyRef.current) return;
    const buffered = pendingOutput.current[activeId] ?? "";
    if (buffered !== "") {
      write(buffered);
      pendingOutput.current[activeId] = "";
    }
  }, [activeId, write]);

  const open = useCallback(async () => {
    if (folder === undefined || folder === "" || busy) return;
    setBusy(true);
    try {
      const info = await openTerminal({ sessionId, path: folder, cols: COLS, rows: ROWS });
      setTerminals((prev) => [...prev, info]);
      setActiveId(info.id);
      pendingOutput.current[info.id] = info.scrollback;
      setError(undefined);
      // Фокус — в терминал: человек нажал «Новый терминал», чтобы печатать.
      window.setTimeout(() => focus(), 0);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }, [folder, busy, sessionId, focus]);

  const close = useCallback(
    async (terminalId: string) => {
      try {
        await closeTerminal(terminalId);
      } catch {
        // Терминал мог закрыться сам — список ниже перечитается.
      }
      delete pendingOutput.current[terminalId];
      await reload();
    },
    [reload],
  );

  // Нажатия клавиш уходят в PTY как есть: Tab дополняет, стрелки листают
  // историю, Ctrl+C прерывает. Ничего не дописываем за человека.
  const handleData = useCallback(
    (data: string) => {
      if (active === undefined || !active.alive) return;
      void writeTerminal(active.id, data).catch((err: unknown) => {
        setError(err instanceof Error ? err.message : String(err));
      });
    },
    [active],
  );

  // Размер сетки сообщает эмулятор — PTY подстраивается под него, иначе вывод
  // переносится не там, где его рисует терминал.
  const handleResize = useCallback(
    (cols: number, rows: number) => {
      if (active === undefined) return;
      void resizeTerminal(active.id, cols, rows).catch(() => undefined);
    },
    [active],
  );

  const handleReady = useCallback(
    (wt: { cols: number; rows: number }) => {
      readyRef.current = true;
      if (active === undefined) return;
      void resizeTerminal(active.id, wt.cols, wt.rows).catch(() => undefined);
      const buffered = pendingOutput.current[active.id] ?? "";
      if (buffered !== "") {
        write(buffered);
        pendingOutput.current[active.id] = "";
      }
      focus();
    },
    [active, write, focus],
  );

  const theme = useMemo(() => (appTheme === "dark" ? "solarized-dark" : "light"), [appTheme]);

  if (folder === undefined || folder === "") {
    return <p className="muted">{t("terminals.noFolderHint")}</p>;
  }

  return (
    <div className="term">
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
          <div className="term__screen">
            <Terminal
              ref={ref}
              className="term__wterm"
              theme={theme}
              autoResize
              onData={handleData}
              onResize={handleResize}
              onReady={handleReady}
              aria-label={t("terminals.screenLabel")}
            />
          </div>
          <p className="term__hint muted">{t("terminals.keysHint")}</p>
        </>
      )}
    </div>
  );
}
