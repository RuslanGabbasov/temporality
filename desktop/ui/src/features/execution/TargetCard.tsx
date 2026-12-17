/** Карточка среды в списке реестра (§13.2): имя, тип, доверие, состояние, действия. */

import type { ReactNode } from "react";

import type { ExecutionTarget } from "../../api/types";
import { Badge, Button, Card } from "../../design";
import { useLocale } from "../../i18n";
import {
  BanIcon,
  BoxIcon,
  ChipIcon,
  MonitorIcon,
  OpenIcon,
  PauseIcon,
  PlayIcon,
  ServerIcon,
  TrashIcon,
} from "./icons";
import {
  connectionLabelKey,
  connectionTone,
  isRevoked,
  trustLabelKey,
  trustTone,
  typeLabelKey,
} from "./targetsModel";

export function targetIcon(type: ExecutionTarget["type"]): ReactNode {
  switch (type) {
    case "workstation":
      return <MonitorIcon />;
    case "server":
      return <ServerIcon />;
    case "vm":
      return <ChipIcon />;
    case "container":
      return <BoxIcon />;
    default:
      return <ServerIcon />;
  }
}

export interface TargetCardProps {
  target: ExecutionTarget;
  onOpen: () => void;
  onToggleAvailability: () => void;
  onRevoke: () => void;
  /** Возврат отозванной среды в строй (§3.5). */
  onReinstate: () => void;
  /** Безвозвратное удаление — только для отозванных сред (§3.5). */
  onDelete: () => void;
}

export function TargetCard({ target, onOpen, onToggleAvailability, onRevoke, onReinstate, onDelete }: TargetCardProps) {
  const { t } = useLocale();
  const revoked = isRevoked(target);
  return (
    <Card
      className="execenv-card"
      title={
        <span className="execenv-card-title">
          <span className="execenv-card-icon" aria-hidden="true">
            {targetIcon(target.type)}
          </span>
          {target.name}
        </span>
      }
      subtitle={
        <span className="execenv-badges">
          <Badge tone="neutral">{t(typeLabelKey(target.type))}</Badge>
          <Badge tone={trustTone(target.trust_level)}>{t(trustLabelKey(target.trust_level))}</Badge>
          <Badge tone={connectionTone(target.connection_state)}>
            {t(connectionLabelKey(target.connection_state))}
          </Badge>
        </span>
      }
      actions={
        // Иконочные кнопки (требование: иконки вместо текста там, где есть
        // устоявшаяся метафора): строка действий всегда влезает по ширине
        // карточки; подписи — в title/aria-label.
        <span className="execenv-actions">
          <Button
            size="sm"
            variant="secondary"
            className="execenv-iconbtn"
            onClick={onOpen}
            icon={<OpenIcon />}
            aria-label={t("execenv.open")}
            title={t("execenv.open")}
          />
          {!revoked && (
            <Button
              size="sm"
              className="execenv-iconbtn"
              onClick={onToggleAvailability}
              icon={target.enabled ? <PauseIcon /> : <PlayIcon />}
              aria-label={target.enabled ? t("execenv.pause") : t("execenv.enable")}
              title={target.enabled ? t("execenv.pause") : t("execenv.enable")}
            />
          )}
          {!revoked && (
            <Button
              size="sm"
              variant="danger"
              className="execenv-iconbtn"
              onClick={onRevoke}
              icon={<BanIcon />}
              aria-label={t("execenv.revoke")}
              title={t("execenv.revoke")}
            />
          )}
          {revoked && (
            <Button
              size="sm"
              className="execenv-iconbtn"
              onClick={onReinstate}
              icon={<PlayIcon />}
              aria-label={t("execenv.reinstate")}
              title={t("execenv.reinstate")}
            />
          )}
          {revoked && (
            <Button
              size="sm"
              variant="danger"
              className="execenv-iconbtn"
              onClick={onDelete}
              icon={<TrashIcon />}
              aria-label={t("execenv.delete")}
              title={t("execenv.delete")}
            />
          )}
        </span>
      }
    >
      <div className="execenv-meta">
        <span className="execenv-meta-item">
          <span className="execenv-meta-label">{t("execenv.fieldAdapter")}</span>
          <code>{target.adapter || "—"}</code>
        </span>
        <span className="execenv-meta-item">
          <span className="execenv-meta-label">{t("execenv.workspaces")}</span>
          <span>{target.workspaces_count}</span>
        </span>
        {target.node_id !== undefined && target.node_id !== "" && (
          <span className="execenv-meta-item">
            <span className="execenv-meta-label">{t("execenv.fieldNode")}</span>
            <code>{target.node_id}</code>
          </span>
        )}
      </div>
    </Card>
  );
}
