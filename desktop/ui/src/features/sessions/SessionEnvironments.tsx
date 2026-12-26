/**
 * Локальная среда разработки в сессии (§7.3 переработки Desktop).
 *
 * «Среда может включать: сервисы; Docker Compose; переменные и конфигурацию
 * запуска; терминалы; логи; точки отладки; локальные базы данных; адреса
 * запущенных приложений. Но это не означает, что все эти сущности должны
 * постоянно отображаться в основном интерфейсе. Открывать среду по явному
 * запросу или при переходе к соответствующей задаче.»
 *
 * Показывается по запросу и читается честно:
 * - сервисы и адреса запущенных приложений — `docker compose ps` (только
 *   чтение); управлять ими из интерфейса мы не лезем — локальное исполнение
 *   идёт через политику и решения человека (§10.5);
 * - переменные и конфигурация запуска — ИМЕНА переменных и путь конфига;
 *   значения не читаются, потому что в `.env` секреты (§17);
 * - терминалы — открыть каталог в терминале человека;
 * - интеграция с IDE (§10.4) — открыть каталог в IDE;
 * - логи — подписка на поток консоли операции (`ecp_console_stream_start`).
 */

import { useCallback, useEffect, useState } from "react";

import { Badge, Button, Spinner } from "../../design";
import type { EnvCommandResult, EnvironmentState, ExecutionTarget, WorkSession } from "../../api/types";
import type { EcpConsoleTail, EcpOperationSummary, EcpSession } from "../../api/ecpTypes";
import { listTargets } from "../execution/targetsApi";
import { listSessions } from "../../api/ecpApi";
import { getDesktopClient } from "../../api/client";
import { linksOfKind } from "./sessionsModel";
import { useLocale } from "../../i18n";

/** Состояние одной привязанной среды (§7.3). */
export interface EnvironmentView {
  target: ExecutionTarget;
  sessions: EcpSession[];
  /** Операции последней активной сессии: команды и их статус. */
  operations: EcpOperationSummary[];
  /** Состояние каталога среды: compose, сервисы, имена переменных. */
  state?: EnvironmentState;
}

export async function loadConsoleTail(operationId: string, project?: string): Promise<EcpConsoleTail | null> {
  return getDesktopClient().invoke<EcpConsoleTail | null>("ecp_console_tail", {
    operation_id: operationId,
    project: project ?? null,
  });
}

/** Состояние среды в каталоге: compose, сервисы, имена переменных (§7.3). */
export async function inspectEnvironment(path: string): Promise<EnvironmentState> {
  return getDesktopClient().invoke<EnvironmentState>("inspect_environment", { path });
}

/** Открыть каталог в терминале человека (§7.3, §10.4). */
export async function openTerminal(path: string): Promise<void> {
  await getDesktopClient().invoke<void>("open_terminal", { path });
}

/** Открыть каталог в IDE (§7.3, §10.4). */
export async function openInIde(path: string): Promise<void> {
  await getDesktopClient().invoke<void>("open_in_ide", { path });
}

/**
 * Выполнить команду в каталоге среды (§7.3 «терминалы»). Идёт через
 * LocalPolicy с решением человека (§10.5) — это санкционированный путь
 * локального исполнения, а не его обход.
 */
export async function runEnvCommand(path: string, command: string): Promise<EnvCommandResult> {
  return getDesktopClient().invoke<EnvCommandResult>("env_run_command", { path, command });
}

/**
 * Управление сервисами среды: `docker compose up|down|restart|logs` (§7.3).
 * Тот же санкционированный путь через политику и решение человека.
 */
export async function runComposeAction(path: string, action: string): Promise<EnvCommandResult> {
  return getDesktopClient().invoke<EnvCommandResult>("env_compose_action", { path, action });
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
      // Каталог среды берём из её рабочей области, если она известна.
      const directory = (active[0] as { working_directory?: string } | undefined)?.working_directory;
      const state = directory === undefined ? undefined : await inspectEnvironment(directory).catch(() => undefined);
      return {
        target,
        sessions,
        operations: report?.operations ?? [],
        state,
      };
    }),
  );
}

export interface SessionEnvironmentsProps {
  session: WorkSession | undefined;
  project?: string;
}

/**
 * Среды разработки сессии: показываются по явному запросу (§7.3, §9.2) — в
 * основном интерфейсе их постоянно нет.
 */
export function SessionEnvironments({ session, project }: SessionEnvironmentsProps) {
  const [open, setOpen] = useState(false);
  const [loading, setLoading] = useState(false);
  const [views, setViews] = useState<EnvironmentView[]>([]);
  const [consoleOp, setConsoleOp] = useState<string | undefined>();
  const [tail, setTail] = useState<EcpConsoleTail | null>(null);
  const [liveLog, setLiveLog] = useState<string | undefined>();
  const [error, setError] = useState<string | undefined>();
  const [loadFailed, setLoadFailed] = useState(false);
  // Терминал и управление сервисами (§7.3): команда и её вывод, подтверждение
  // для опасных действий.
  const [command, setCommand] = useState("");
  const [commandResult, setCommandResult] = useState<EnvCommandResult | undefined>();
  const [running, setRunning] = useState(false);
  const [confirmAction, setConfirmAction] = useState<{ path: string; action: string } | undefined>();
  const { t } = useLocale();

  const toggle = useCallback(async () => {
    if (open) {
      setOpen(false);
      return;
    }
    setOpen(true);
    if (session === undefined) return;
    setLoading(true);
    setLoadFailed(false);
    try {
      setViews(await loadSessionEnvironments(session));
    } catch (err) {
      // Сбой чтения сред — не «сред нет»: говорим об этом прямо.
      setViews([]);
      setLoadFailed(true);
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, [open, session]);

  const showConsole = useCallback(
    async (operationId: string) => {
      if (consoleOp === operationId) {
        setConsoleOp(undefined);
        setTail(null);
        setLiveLog(undefined);
        return;
      }
      setConsoleOp(operationId);
      setLiveLog(undefined);
      setTail(await loadConsoleTail(operationId, project));
    },
    [consoleOp, project],
  );

  // Подписка на поток консоли операции (§7.3 «логи»): живой вывод, пока
  // человек смотрит. Отписка обязательна — иначе поток живёт без зрителя.
  const followLog = useCallback(
    async (operationId: string) => {
      const subscriptionId = `session-${operationId}`;
      try {
        await getDesktopClient().invoke("ecp_console_stream_start", {
          subscription_id: subscriptionId,
          operation_id: operationId,
          project: project ?? null,
          from_seq: null,
        });
        setLiveLog(subscriptionId);
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      }
    },
    [project],
  );

  const stopLog = useCallback(async (subscriptionId: string) => {
    await getDesktopClient().invoke("ecp_console_stream_stop", { subscription_id: subscriptionId }).catch(() => undefined);
    setLiveLog(undefined);
  }, []);

  // Отписка при уходе из раздела: поток не должен жить без зрителя.
  useEffect(() => {
    if (liveLog === undefined) return;
    return () => {
      void getDesktopClient()
        .invoke("ecp_console_stream_stop", { subscription_id: liveLog })
        .catch(() => undefined);
    };
  }, [liveLog]);

  const openExternal = useCallback(async (path: string, kind: "terminal" | "ide") => {
    try {
      if (kind === "terminal") await openTerminal(path);
      else await openInIde(path);
      setError(undefined);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }, []);

  // Выполнить команду в каталоге среды (§7.3 «терминалы»): человек нажал
  // «Выполнить» — это и есть его решение о запуске команды (§10.5).
  const runCommand = useCallback(async (path: string) => {
    if (command.trim() === "") return;
    setRunning(true);
    try {
      setCommandResult(await runEnvCommand(path, command));
      setError(undefined);
    } catch (err) {
      setCommandResult({ output: "", error: err instanceof Error ? err.message : String(err) });
    } finally {
      setRunning(false);
    }
  }, [command]);

  // Управление сервисами (§7.3): up/down/restart меняют состояние машины,
  // поэтому требуют подтверждения, а не одного клика.
  const confirmCompose = useCallback(async () => {
    if (confirmAction === undefined) return;
    setRunning(true);
    try {
      setCommandResult(await runComposeAction(confirmAction.path, confirmAction.action));
      setConfirmAction(undefined);
      setError(undefined);
      // Состояние среды после действия перечитывается, а не предполагается.
      if (session !== undefined) setViews(await loadSessionEnvironments(session));
    } catch (err) {
      setCommandResult({ output: "", error: err instanceof Error ? err.message : String(err) });
    } finally {
      setRunning(false);
    }
  }, [confirmAction, session]);

  return (
    <section className="session-workspace__environments">
      <Button variant="ghost" size="sm" onClick={() => void toggle()} aria-expanded={open}>
        {open ? t("sessions.environments.hide") : t("sessions.environments.show")}
      </Button>
      {error && <div className="error-banner">{error}</div>}
      {open && (
        loading ? (
          <Spinner label={t("sessions.environments.loading")} />
        ) : loadFailed ? (
          <p className="repo-warning">{t("sessions.environments.loadError")}</p>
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
                  <span className="muted">{t("sessions.environments.sessions", { count: view.sessions.length })}</span>
                )}

                {/* Состояние каталога среды: сервисы, адреса, переменные. */}
                {view.state !== undefined && (
                  <div className="session-workspace__env-state">
                    <div className="session-workspace__checkout-head">
                      <span className="session-workspace__item-path">{view.state.path}</span>
                      <Button variant="ghost" size="sm" onClick={() => void openExternal(view.state!.path, "terminal")}>
                        {t("sessions.environments.openTerminal")}
                      </Button>
                      <Button variant="ghost" size="sm" onClick={() => void openExternal(view.state!.path, "ide")}>
                        {t("sessions.environments.openIde")}
                      </Button>
                    </div>
                    {view.state.compose_file !== undefined && (
                      <span className="muted">
                        {t("sessions.environments.compose", { file: view.state.compose_file })}
                      </span>
                    )}
                    {view.state.services.length > 0 && (
                      <ul className="session-workspace__items">
                        {view.state.services.map((service) => (
                          <li key={service.name} className="session-workspace__item">
                            <span>{service.name}</span>
                            <Badge tone={service.state === "running" ? "success" : "neutral"}>{service.state}</Badge>
                            {/* Адреса запущенных приложений (§7.3). */}
                            {service.ports.length > 0 && (
                              <span className="session-workspace__item-path">{service.ports.join(", ")}</span>
                            )}
                            {service.health !== "" && <span className="muted">{service.health}</span>}
                          </li>
                        ))}
                      </ul>
                    )}
                    {view.state.env_vars.length > 0 && (
                      <span className="muted">
                        {t("sessions.environments.envVars", { list: view.state.env_vars.join(", ") })}
                      </span>
                    )}
                    {/* Терминал среды (§7.3): команда в каталоге, вывод ниже. */}
                    <div className="session-workspace__checkout-actions">
                      <input
                        className="session-create__project"
                        value={command}
                        onChange={(event) => setCommand(event.target.value)}
                        placeholder={t("sessions.environments.commandPlaceholder")}
                        aria-label={t("sessions.environments.commandLabel")}
                      />
                      <Button size="sm" disabled={running} onClick={() => void runCommand(view.state!.path)}>
                        {running ? t("sessions.environments.running") : t("sessions.environments.runCommand")}
                      </Button>
                    </div>
                    {/* Управление сервисами (§7.3): меняют состояние машины,
                        поэтому спрашивают подтверждение. */}
                    {view.state.compose_file !== undefined && (
                      <div className="session-workspace__checkout-actions">
                        {(["up", "down", "restart", "logs"] as const).map((action) => (
                          <Button
                            key={action}
                            variant="ghost"
                            size="sm"
                            disabled={running}
                            onClick={() =>
                              action === "logs"
                                ? void runComposeAction(view.state!.path, "logs").then(setCommandResult)
                                : setConfirmAction({ path: view.state!.path, action })
                            }
                          >
                            {t(`sessions.environments.compose_${action}` as never)}
                          </Button>
                        ))}
                      </div>
                    )}
                    {confirmAction !== undefined && (
                      <div className="session-workspace__apply">
                        <span className="repo-warning">
                          {t("sessions.environments.confirmCompose", { action: confirmAction.action })}
                        </span>
                        <Button size="sm" disabled={running} onClick={() => void confirmCompose()}>
                          {t("sessions.environments.confirmYes")}
                        </Button>
                        <Button variant="ghost" size="sm" onClick={() => setConfirmAction(undefined)}>
                          {t("sessions.environments.confirmNo")}
                        </Button>
                      </div>
                    )}
                    {commandResult !== undefined && (
                      <div className="session-workspace__diff">
                        {commandResult.error !== undefined && commandResult.error !== "" && (
                          <span className="repo-warning">{commandResult.error}</span>
                        )}
                        <pre className="session-workspace__diff-text">{commandResult.output}</pre>
                      </div>
                    )}
                    {view.state.error !== undefined && view.state.error !== "" && (
                      <span className="repo-warning">{view.state.error}</span>
                    )}
                  </div>
                )}

                {/* Операции среды: команды, которые в ней выполнялись, и их логи. */}
                {view.operations.slice(-5).map((operation) => (
                  <div key={operation.operation_id} className="session-workspace__checkout-head">
                    <span className="session-workspace__item-path">
                      {operation.title ?? operation.name ?? operation.command ?? operation.operation_id}
                    </span>
                    <Badge tone={operation.status === "failed" ? "warning" : "neutral"}>{operation.status}</Badge>
                    <Button variant="ghost" size="sm" onClick={() => void showConsole(operation.operation_id)}>
                      {consoleOp === operation.operation_id ? t("sessions.environments.hideLog") : t("sessions.environments.showLog")}
                    </Button>
                    {consoleOp === operation.operation_id && liveLog === undefined && (
                      <Button variant="ghost" size="sm" onClick={() => void followLog(operation.operation_id)}>
                        {t("sessions.environments.followLog")}
                      </Button>
                    )}
                    {liveLog !== undefined && consoleOp === operation.operation_id && (
                      <Button variant="ghost" size="sm" onClick={() => void stopLog(liveLog)}>
                        {t("sessions.environments.stopLog")}
                      </Button>
                    )}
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
