/**
 * Живая консоль run_command в трассе десктопа — тонкая обёртка над общим
 * `ConsolePanel` из @temporality/ui-core. Вся механика панели (снапшот →
 * подписка → ретраи 404 → журнальная копия, автоследование, ANSI-сегменты,
 * шапка со статусом) общая с вебом; здесь — только мост на платформу:
 *
 *  - снапшот — Tauri-команда `ecp_console_tail`; её отказ или null
 *    закрывается фолбэком на уже известный `detail` строки (трасса хранит
 *    снимок вывода), а если и его нет — честной ошибкой «404», по которой
 *    общий компонент ретраит живую операцию, а не показывает мёртвую консоль;
 *  - поток — `ecp_console_stream_start` плюс события `desktop://console-stream`:
 *    конверты (serde `tag = "kind"`, см. src-tauri/commands/ecp.rs) переводятся
 *    в общие ConsoleFrame, чужие подписки отфильтровываются по subscription_id;
 *  - подписи — словарь десктопа, буфер обмена — navigator.clipboard.
 *
 * `live` берётся из записи `tool.running`: подписка открывается только на
 * живой строке и гасится одним AbortController при размонтировании/сворачивании
 * (NFR-9: ровно одна подписка на раскрытую строку).
 */

import { useCallback, useMemo } from "react";

import { getDesktopClient } from "../../api/client";
import type { EcpConsoleTail } from "../../api/ecpTypes";
import type { AgentRunTraceEntry } from "../../api/types";
import { useLocale } from "../../i18n";
import {
  ConsolePanel as ConsolePanelView,
  consoleStateFromTail,
  type ConsoleFrame,
  type ConsoleState,
  type ConsoleTransport,
} from "@temporality/ui-core";

// Общие стили панели: цвета через --console-* с дефолтами веб-темы, их
// переопределяет тема десктопа — подключает этот файл, как TracePreview.css.
import "@temporality/ui-core/trace/consolePanel.css";

/** Конверт события `desktop://console-stream` (serde tag = "kind"). */
interface ConsoleStreamEnvelope {
  subscription_id: string;
  operation_id: string;
  kind: "chunk" | "dropped" | "done" | "reconnecting" | "error";
  /** kind=chunk: поток и текст чанка. */
  stream?: string;
  seq?: number;
  text?: string;
  /** kind=done: код выхода (null — завершено без кода). */
  exit_code?: number | null;
  last_seq?: number;
  /** kind=reconnecting / kind=error: служебные поля. */
  attempt?: number;
  message?: string;
}

// Счётчик подписок: id должен быть уникальным внутри процесса — ядро держит
// живые потоки в реестре по нему, повторный id перезапустил бы чужой поток.
let subscriptionSeq = 0;

/**
 * Конверт потока → общий ConsoleFrame: chunk идёт событием своего потока
 * (stdout/stderr) с JSON-чанком, done — событием done с кодом выхода.
 * dropped/reconnecting/error в текст не складываются: о них панель говорит
 * статусом, а не строкой вывода.
 */
function consoleFrameOf(payload: ConsoleStreamEnvelope): ConsoleFrame | null {
  if (payload.kind === "chunk" && typeof payload.stream === "string" && typeof payload.text === "string") {
    return { event: payload.stream, data: JSON.stringify({ chunk: payload.text }) };
  }
  if (payload.kind === "done") {
    return { event: "done", data: JSON.stringify({ exit_code: payload.exit_code ?? null }) };
  }
  return null;
}

/**
 * Транспорт консоли поверх Tauri-команд. `entry` замыкается ради фолбэка:
 * если ядро не отдаёт снапшот, строка показывает уже известный `detail` —
 * трасса читается и без сервера.
 */
function buildTransport(entry: AgentRunTraceEntry): ConsoleTransport {
  return {
    async loadTail(operationId: string, project: string): Promise<ConsoleState> {
      let tail: EcpConsoleTail | null = null;
      try {
        tail = await getDesktopClient().invoke<EcpConsoleTail | null>("ecp_console_tail", {
          operation_id: operationId,
          project,
        });
      } catch {
        // Команды нет / ядро не отвечает — ниже общий фолбэк на detail.
      }
      if (tail !== null) return consoleStateFromTail(operationId, tail);
      const detail = entry.detail ?? "";
      if (detail !== "") {
        // Снимок уже лежит в трассе: показываем его как завершённый хвост —
        // подписка на поток не нужна, строка работает и без сервера.
        return consoleStateFromTail(operationId, {
          stdout_tail: detail,
          done: true,
          exit_code: entry.exit_code ?? null,
        });
      }
      // Ни хвоста, ни тела — честный «404»: по нему общий компонент ретраит
      // живую операцию вместо немедленного «консоль мертва».
      throw new Error(`console tail ${operationId}: 404 not found`);
    },
    subscribe(operationId, project, onFrame, signal) {
      if (signal.aborted) return;
      const subscriptionId = `${operationId}-${Date.now()}-${(subscriptionSeq += 1)}`;
      let unlisten: (() => void) | null = null;
      let stopped = false;
      const stop = (): void => {
        if (stopped) return;
        stopped = true;
        unlisten?.();
        unlisten = null;
        // Отписка отдельной командой: signal гасит только клиентский слушатель,
        // поток в ядре продолжил бы качать события в пустоту.
        void getDesktopClient()
          .invoke("ecp_console_stream_stop", { subscription_id: subscriptionId })
          .catch(() => undefined);
      };
      signal.addEventListener("abort", stop, { once: true });
      void (async () => {
        try {
          await getDesktopClient().invoke("ecp_console_stream_start", {
            subscription_id: subscriptionId,
            operation_id: operationId,
            project,
          });
          if (stopped) return;
          const { listen } = await import("@tauri-apps/api/event");
          const drop = await listen<ConsoleStreamEnvelope>("desktop://console-stream", (event) => {
            if (stopped) return;
            const payload = event.payload;
            // Фильтр по подписке: событие адресовано этой панели, а не чужой.
            if (payload.subscription_id !== subscriptionId) return;
            const frame = consoleFrameOf(payload);
            if (frame !== null) onFrame(frame);
          });
          if (stopped) {
            // abort пришёл, пока listen резолвился — слушатель уже лишний.
            drop();
            return;
          }
          unlisten = drop;
        } catch {
          // Вне Tauri канала событий нет (браузерная разработка, тесты без
          // мока) — подписка молча не стартует, панель живёт на снапшоте.
        }
      })();
    },
  };
}

export interface ConsolePanelProps {
  /** Запись трейса: operation_id адресует консоль, detail — фолбэк снапшота. */
  entry: AgentRunTraceEntry;
  /** Проект рана: адресует консоль в ядре; без него уходит пустым. */
  project?: string;
}

export function ConsolePanel({ entry, project }: ConsolePanelProps) {
  const { t } = useLocale();
  const operationId = entry.operation_id;
  // Транспорт строится от записи: фолбэк на detail живёт ровно столько же,
  // сколько показывается строка трассы.
  const transport = useMemo(() => buildTransport(entry), [entry]);
  const onCopy = useCallback((text: string) => {
    // Своего хелпера копирования в ui/api нет; отказ буфера (http-контекст,
    // права) не должен ронять панель — кнопка просто не подтверждится.
    void navigator.clipboard?.writeText(text).catch(() => undefined);
  }, []);

  // Хуки — до раннего return: набор хуков не должен зависеть от данных записи.
  if (operationId === undefined) return null;

  return (
    <ConsolePanelView
      operationId={operationId}
      project={project ?? ""}
      // Подписка на поток — только пока инструмент выполняется (живая строка).
      live={entry.running === true}
      transport={transport}
      labels={{
        live: t("agents.console.live"),
        lost: t("agents.console.lost"),
        exited: (code) => t("agents.console.exited", { code }),
        savedCopy: t("agents.console.savedCopy"),
        waiting: t("agents.console.waiting"),
        empty: t("agents.console.empty"),
        lostHint: t("agents.console.lostHint"),
        copy: t("agents.console.copy"),
        toTail: t("agents.console.toTail"),
      }}
      onCopy={onCopy}
    />
  );
}
