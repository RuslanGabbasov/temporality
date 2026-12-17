/**
 * «Мой компьютер» (§13.1, §3.2): тумблер доступности своей машины для задач
 * Temporality поверх workstation-среды реестра (`ws-<nodeID>`).
 *
 * Доступность ≠ доступ: включение не выдаёт полномочий — для каждой задачи
 * требуется отдельный Mandate (§1.1). Секреты подключения не отображаются.
 */

import { useCallback, useEffect, useState } from "react";

import type { ExecutionTarget } from "../../api/types";
import { Badge, Button, Spinner, Toggle } from "../../design";
import { useLocale } from "../../i18n";
import { getTargetDetail, listTargets, reinstateWorkstation, updateTarget } from "../execution/targetsApi";
import {
  availabilityUpdate,
  connectionLabelKey,
  connectionTone,
  findWorkstationTarget,
  formatLastSeen,
  isRevoked,
} from "../execution/targetsModel";

export interface MyWorkstationViewProps {
  target?: ExecutionTarget;
  lastSeenAt?: string;
  error?: string | null;
  onToggle: (enable: boolean) => void;
}

/** Чистое представление состояния машины (§13.1). */
export function MyWorkstationView({ target, lastSeenAt, error, onToggle }: MyWorkstationViewProps) {
  const { t } = useLocale();
  if (error !== undefined && error !== null) {
    return <p className="settings-muted">{t("settings.workstationLoadError", { error })}</p>;
  }
  if (target === undefined) {
    // Машина вне реестра (удалена или ещё не обнаружена, §3.5): возврат —
    // явное действие пользователя.
    return (
      <div className="settings-workstation">
        <p className="settings-muted">{t("settings.workstationMissing")}</p>
        <Button variant="secondary" onClick={() => onToggle(true)}>
          {t("settings.workstationReinstate")}
        </Button>
      </div>
    );
  }
  const revoked = isRevoked(target);
  return (
    <div className="settings-workstation">
      <Toggle
        checked={target.enabled && !revoked}
        onChange={onToggle}
        label={t("settings.workstationToggle")}
        hint={revoked ? t("settings.workstationReinstateHint") : t("settings.workstationHint")}
      />
      <div className="settings-workstation-status">
        <span className="settings-stat-label">{t("settings.workstationConnector")}</span>
        <Badge tone={connectionTone(target.connection_state)}>
          {t(connectionLabelKey(target.connection_state))}
        </Badge>
        <span className="settings-muted">
          {t("settings.workstationLastSeen", { time: formatLastSeen(lastSeenAt) })}
        </span>
        {revoked && <Badge tone="danger">{t("settings.workstationRevoked")}</Badge>}
      </div>
    </div>
  );
}

/** Контейнер: состояние workstation-среды из реестра и PATCH доступности (§3.5). */
export function MyWorkstation() {
  const [target, setTarget] = useState<ExecutionTarget | undefined>(undefined);
  const [lastSeenAt, setLastSeenAt] = useState<string | undefined>(undefined);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);

  const load = useCallback(async () => {
    try {
      const targets = await listTargets();
      const workstation = findWorkstationTarget(targets);
      setTarget(workstation);
      setError(null);
      if (workstation !== undefined) {
        const detail = await getTargetDetail(workstation.id).catch(() => null);
        if (detail !== null) {
          setTarget(detail.target);
          setLastSeenAt(detail.last_seen_at);
        }
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const onToggle = (enable: boolean) => {
    void (async () => {
      try {
        if (target === undefined) {
          // Машина вне реестра — вернуть в строй (§3.5): снимается отзыв
          // узла и восстанавливается workstation-цель.
          await reinstateWorkstation();
          await load();
          return;
        }
        const wasRevoked = isRevoked(target);
        const updated = await updateTarget(availabilityUpdate(target, enable));
        setTarget(updated);
        setError(null);
        if (enable && wasRevoked) {
          // Возврат из отзыва меняет и узел машины — перечитываем состояние.
          await load();
        }
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      }
    })();
  };

  if (loading) {
    return <Spinner />;
  }
  return <MyWorkstationView target={target} lastSeenAt={lastSeenAt} error={error} onToggle={onToggle} />;
}
