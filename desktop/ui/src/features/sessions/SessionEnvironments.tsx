/**
 * Локальная среда разработки в сессии (§7.3 переработки Desktop).
 *
 * «В сессии можно связать одну или несколько сред разработки. Среда может
 * включать: сервисы; Docker Compose; переменные и конфигурацию запуска;
 * терминалы; логи; точки отладки; локальные базы данных; адреса запущенных
 * приложений. Но это не означает, что все эти сущности должны постоянно
 * отображаться в основном интерфейсе. Открывать среду по явному запросу или
 * при переходе к соответствующей задаче.»
 *
 * Здесь — то, что уже есть в платформе и честно читается: реестр сред
 * (Execution Target), сессии исполнения на них, операции и хвосты вывода
 * (терминалы и логи). Своей реализации исполнения тут нет — только показ
 * существующего, по запросу человека.
 */

import { useCallback, useState } from "react";

import { Badge, Button, Spinner } from "../../design";
import type { ExecutionTarget } from "../../api/types";
import type { EcpConsoleTail, EcpOperationSummary, EcpSession } from "../../api/ecpTypes";
import { listTargets } from "../execution/targetsApi";
import { listSessions } from "../../api/ecpApi";
import { getDesktopClient } from "../../api/client";
import { linksOfKind } from "./sessionsModel";
import type { WorkSession } from "../../api/types";
import { useLocale } from "../../i18n";

/** Состояние одной привязанной среды (§7.3). */
export interface EnvironmentView {
  target: ExecutionTarget;
  sessions: EcpSession[];
  /** Операции последней активной сессии: команды и их статус. */
  operations: EcpOperationSummary[];
}

/** Хвост вывода операции: терминал и логи (§7.3). */
export async function loadConsoleTail(operationId: string, project?: string): Promise<EcpConsoleTail | null> {
  return getDesktopClient().invoke<EcpConsoleTail | null>("ecp_console_tail", {
    operation_id: operationId,
    project: project ?? null,
  });
}

/** Привязанные к сессии среды разработки с их состоянием. */
export async function loadSessionEnvironments(session: WorkSession): Promise<EnvironmentView[]> {
  const linked = new Set(linksOfKind(session, "environment").map((link) => link.ref_id));
  if (linked.size === 0) return [];
  const targets = await listTargets().catch(() => [] as ExecutionTarget[]);
  const mine = targets.filter((target) => linked.has(target.id));
  return Promise.all(
    mine.map(async (target) => {
      const sessions = await listSessions({ target_id: target.id }).catch(() => [] as EcpSession[]);
      const active = sessions.filter((item) => !item.closed);
      const runId = active[0]?.run_id;
      const report =
        runId === undefined
          ? undefined
          : await getDesktopClient()
              .invoke<{ operations: EcpOperationSummary[] } | null>("ecp_run_operations", { run_id: runId })
              .catch(() => null);
      return {
        target,
        sessions,
        operations: report?.operations ?? [],
      };
    }),
  );
}

export interface SessionEnvironmentsProps {
  session: WorkSession | undefined;
  project?: string;
}

/**
 * Среды разработки сессии: показываются по явному запросу (§7.3, §9.2) —
 * в основном интерфейсе их постоянно нет.
 */
export function SessionEnvironments({ session, project }: SessionEnvironmentsProps) {
  const [open, setOpen] = useState(false);
  const [loading, setLoading] = useState(false);
  const [views, setViews] = useState<EnvironmentView[]>([]);
  const [consoleOp, setConsoleOp] = useState<string | undefined>();
  const [tail, setTail] = useState<EcpConsoleTail | null>(null);
  const { t } = useLocale();

  const toggle = useCallback(async () => {
    if (open) {
      setOpen(false);
      return;
    }
    setOpen(true);
    if (session === undefined) return;
    setLoading(true);
    try {
      setViews(await loadSessionEnvironments(session));
    } finally {
      setLoading(false);
    }
  }, [open, session]);

  const showConsole = useCallback(
    async (operationId: string) => {
      if (consoleOp === operationId) {
        setConsoleOp(undefined);
        setTail(null);
        return;
      }
      setConsoleOp(operationId);
      setTail(await loadConsoleTail(operationId, project));
    },
    [consoleOp, project],
  );

  return (
    <section className="session-workspace__environments">
      <Button variant="ghost" size="sm" onClick={() => void toggle()} aria-expanded={open}>
        {open ? t("sessions.environments.hide") : t("sessions.environments.show")}
      </Button>
      {open && (
        loading ? (
          <Spinner label={t("sessions.environments.loading")} />
        ) : views.length === 0 ? (
          <p className="muted">{t("sessions.environments.empty")}</p>
        ) : (
          <ul className="session-workspace__items">
            {views.map((view) => (
              <li key={view.target.id} className="session-workspace__item session-workspace__item--result">
                <div className="session-workspace__checkout-head">
                  <span>{view.target.name}</span>
                  <Badge tone={view.target.enabled ? "success" : "neutral"}>{view.target.type}</Badge>
                  <span className="muted">{view.target.connection_state}</span>
                </div>
                {view.sessions.length > 0 && (
                  <span className="muted">
                    {t("sessions.environments.sessions", { count: view.sessions.length })}
                  </span>
                )}
                {/* Операции среды: команды, которые в ней выполнялись. */}
                {view.operations.slice(-5).map((operation) => (
                  <div key={operation.operation_id} className="session-workspace__checkout-head">
                    <span className="session-workspace__item-path">{operation.title ?? operation.name ?? operation.command ?? operation.operation_id}</span>
                    <Badge tone={operation.status === "failed" ? "warning" : "neutral"}>{operation.status}</Badge>
                    <Button variant="ghost" size="sm" onClick={() => void showConsole(operation.operation_id)}>
                      {consoleOp === operation.operation_id ? t("sessions.environments.hideLog") : t("sessions.environments.showLog")}
                    </Button>
                  </div>
                ))}
                {consoleOp !== undefined && tail !== null && (
                  <pre className="session-workspace__diff-text">{tail.stdout_tail ?? tail.stderr_tail ?? ""}</pre>
                )}
                {consoleOp !== undefined && tail === null && (
                  <p className="muted">{t("sessions.environments.logUnavailable")}</p>
                )}
              </li>
            ))}
          </ul>
        )
      )}
    </section>
  );
}
