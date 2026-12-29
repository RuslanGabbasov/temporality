/**
 * Терминалы и локальные сервисы сессии (§8.4 ТЗ next-ux-refactoring2).
 *
 * «Важно: не смешивать процессы разных сессий; не завершать процессы при
 * переключении; показывать фактическое состояние; позволять вернуться к
 * нужному терминалу; не создавать дубликаты сервисов при повторном открытии
 * сессии; не запускать процессы автоматически без понятной политики».
 *
 * Отсюда честное устройство: Temporality показывает то, что действительно
 * контролирует, — рабочий каталог сессии, сервисы docker compose в нём и
 * операции локального исполнителя. Интерактивный PTY внутри приложения не
 * выдумывается: терминал открывается в системном приложении, а состояние
 * сервисов читается фактическое.
 */

import { useCallback, useEffect, useState } from "react";

import type { EnvironmentState, ExecutionNode } from "../../api/types";
import { Badge, Button, EmptyState, cx } from "../../design";
import { useLocale } from "../../i18n";
import { inspectEnvironment, openInIde, openTerminal } from "../environment/env";
import { TerminalPane } from "./TerminalPane";
import { getDesktopClient } from "../../api/client";
import { FolderPicker } from "./FolderPicker";
import { loadEnvironment } from "./model";

export interface TerminalsViewProps {
  sessionId: string;
  folder?: string;
}

export function TerminalsView({ sessionId, folder }: TerminalsViewProps) {
  const { t } = useLocale();
  const [state, setState] = useState<EnvironmentState | undefined>();
  const [node, setNode] = useState<ExecutionNode | undefined>();
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | undefined>();

  const path = folder ?? loadEnvironment(sessionId).checkoutPath;

  const reload = useCallback(async () => {
    if (path === undefined || path === "") {
      setState(undefined);
      return;
    }
    setLoading(true);
    try {
      const [environment, nodes] = await Promise.all([
        inspectEnvironment(path).catch((err: unknown) => ({
          path,
          services: [],
          env_vars: [],
          is_git: false,
          error: err instanceof Error ? err.message : String(err),
        }) as EnvironmentState),
        getDesktopClient()
          .invoke<ExecutionNode[]>("list_execution_nodes")
          .then((list) => list ?? [])
          .catch(() => [] as ExecutionNode[]),
      ]);
      setState(environment);
      setNode(nodes[0]);
      setError(undefined);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, [path]);

  useEffect(() => {
    void reload();
  }, [reload]);

  const [picking, setPicking] = useState(false);

  if (path === undefined || path === "") {
    return (
      <section className="terminals">
        {picking ? (
          <FolderPicker autoFocus onPick={() => setPicking(false)} onCancel={() => setPicking(false)} />
        ) : (
          <EmptyState
            compact
            title={t("terminals.noFolder")}
            description={t("terminals.noFolderHint")}
            action={
              <Button variant="secondary" size="sm" onClick={() => setPicking(true)}>
                {t("changes.attach")}
              </Button>
            }
          />
        )}
      </section>
    );
  }

  return (
    <section className="terminals">
      <header className="terminals__head">
        <div>
          <h2>{t("terminals.title")}</h2>
          <p className="terminals__path">{path}</p>
        </div>
        <div className="terminals__actions">
          {/* Встроенный терминал — основной путь; системный остаётся для тех,
              кто привык работать в своём (§9.2 «интеграция с инструментами»). */}
          <Button variant="ghost" size="sm" onClick={() => openTerminal(path)}>
            {t("terminals.openExternal")}
          </Button>
          <Button variant="ghost" size="sm" onClick={() => openInIde(path)}>
            {t("terminals.openInIde")}
          </Button>
          <Button variant="ghost" size="sm" onClick={() => void reload()} disabled={loading}>
            {t("common.refresh")}
          </Button>
        </div>
      </header>

      {error !== undefined && <div className="error-banner">{error}</div>}
      {state?.error !== undefined && <p className="muted">{state.error}</p>}

      <TerminalPane sessionId={sessionId} folder={path} />

      <div className="terminals__grid">
        <section className="terminals__block">
          <h3>{t("terminals.services")}</h3>
          {state === undefined || state.services.length === 0 ? (
            <p className="muted">{t("terminals.noServices")}</p>
          ) : (
            <ul className="terminals__services">
              {state.services.map((service) => (
                <li key={service.name} className="terminals__service">
                  <span
                    className={cx(
                      "terminals__service-dot",
                      service.state === "running" && "terminals__service-dot--live",
                    )}
                    aria-hidden="true"
                  />
                  <span className="terminals__service-name">{service.name}</span>
                  <Badge tone={service.state === "running" ? "success" : "neutral"}>{service.state}</Badge>
                  {service.ports.length > 0 && <span className="muted">{service.ports.join(", ")}</span>}
                </li>
              ))}
            </ul>
          )}
        </section>

        <section className="terminals__block">
          <h3>{t("terminals.executor")}</h3>
          {node === undefined ? (
            <p className="muted">{t("terminals.noExecutor")}</p>
          ) : (
            <dl className="terminals__node">
              <dt>{t("terminals.nodeName")}</dt>
              {/* Имя машины, а не идентификатор учётной записи: сервер
                  перезаписывает owner идентификатором пользователя, и в
                  карточке было видно «user-cd2cf1fa127654bb» вместо имени
                  компьютера. */}
              <dd>{node.name ?? node.host_user ?? node.owner}</dd>
              <dt>{t("terminals.nodeState")}</dt>
              <dd>
                <Badge tone={node.connection_state === "connected" ? "success" : "warning"}>
                  {connectionLabel(node.connection_state, t)}
                </Badge>
              </dd>
              <dt>{t("terminals.nodeTools")}</dt>
              <dd className="muted">{node.available_tools.join(", ")}</dd>
            </dl>
          )}
          {/* §4.2 «Внешние процессы, которые нельзя безопасно восстановить,
              должны отображаться с честным статусом. Не имитируй их работу». */}
          <p className="muted terminals__note">{t("terminals.note")}</p>
        </section>
      </div>
    </section>
  );
}

/**
 * Состояние узла по-человечески.
 *
 * Раньше в карточке печаталось сырое «unavailable» или «connected» — это
 * слова протокола, а не ответ на вопрос «работает ли мой локальный
 * исполнитель».
 */
function connectionLabel(state: ExecutionNode["connection_state"], t: (key: never) => string): string {
  switch (state) {
    case "connected":
      return t("terminals.state.connected" as never);
    case "unavailable":
      return t("terminals.state.unavailable" as never);
    case "disconnected":
      return t("terminals.state.disconnected" as never);
    case "revoked":
      return t("terminals.state.revoked" as never);
    default:
      return state;
  }
}
