/**
 * Terminal Output (docs/execution-control-plane.md §10.2 D, §5.5): вывод
 * stdout/stderr операции из консоли ядра (`GET /v1/agent/console/{id}`).
 *
 * Консоль живёт в памяти ядра (§11.1): снапшот опрашивается, пока операция
 * идёт; если данных нет — честное «нет данных по разделу» (§2.5), без пустой
 * заглушки-имитации.
 */

import { useCallback, useEffect, useState } from "react";

import type { EcpConsoleTail } from "../../api/ecpTypes";
import { ecpErrorMessage, fetchConsoleTail } from "../../api/ecpApi";
import { useLocale } from "../../i18n";
import { TerminalIcon } from "../controlRoom/icons";

/** Опрос снапшота, пока операция выполняется. */
const POLL_MS = 2_500;

export interface TerminalOutputProps {
  operationId: string;
  project?: string;
  /** Операция ещё идёт — вывод обновляется без перезагрузки (§22.6). */
  active: boolean;
}

export function TerminalOutput({ operationId, project, active }: TerminalOutputProps) {
  const { t } = useLocale();
  const [tail, setTail] = useState<EcpConsoleTail | null | undefined>(undefined);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      const next = await fetchConsoleTail(operationId, project);
      setTail(next);
      setError(null);
    } catch (failure) {
      setError(ecpErrorMessage(failure));
    }
  }, [operationId, project]);

  useEffect(() => {
    setTail(undefined);
    setError(null);
    void load();
  }, [load]);

  useEffect(() => {
    if (!active || tail === null) return;
    const timer = globalThis.setInterval(() => void load(), POLL_MS);
    return () => globalThis.clearInterval(timer);
  }, [active, tail, load]);

  const stdout = tail?.stdout_tail ?? "";
  const stderr = tail?.stderr_tail ?? "";
  const empty = tail === null || (stdout === "" && stderr === "");

  return (
    <section className="ecp-section">
      <h3>
        <TerminalIcon /> {t("ecp.live.terminal")}
        {tail != null && tail.done === true && (
          <span className="ecp-muted">
            {" "}
            {t("ecp.live.terminalExit", { code: tail.exit_code ?? "—" })}
          </span>
        )}
      </h3>
      {error !== null && <p className="ecp-status ecp-status--error">{error}</p>}
      {tail === undefined && error === null && <p className="ecp-status">{t("ecp.loading")}</p>}
      {empty && error === null && tail !== undefined && (
        <p className="ecp-section__empty">{t("ecp.live.noSectionData")}</p>
      )}
      {!empty && (
        <>
          {stdout !== "" && (
            <pre className="ecp-terminal" aria-label="stdout">
              {stdout}
            </pre>
          )}
          {stderr !== "" && (
            <pre className="ecp-terminal ecp-terminal--stderr" aria-label="stderr">
              {stderr}
            </pre>
          )}
          {tail?.truncated === true && <p className="ecp-status">{t("ecp.live.terminalTruncated")}</p>}
        </>
      )}
    </section>
  );
}
