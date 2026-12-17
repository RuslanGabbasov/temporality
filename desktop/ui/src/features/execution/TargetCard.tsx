/** Карточка среды в списке реестра (§13.2): имя, тип, доверие, состояние, действия. */

import type { ReactNode } from "react";

import type { ExecutionTarget } from "../../api/types";
import { Badge, Button, Card } from "../../design";
import { useLocale } from "../../i18n";
import { BanIcon, BoxIcon, ChipIcon, MonitorIcon, PauseIcon, PlayIcon, ServerIcon, TrashIcon } from "./icons";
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
  /** Безвозвратное удаление — только для отозванных сред (§3.5). */
  onDelete: () => void;
}

export function TargetCard({ target, onOpen, onToggleAvailability, onRevoke, onDelete }: TargetCardProps) {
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
        <span className="execenv-actions">
          <Button size="sm" variant="secondary" onClick={onOpen}>
            {t("execenv.open")}
          </Button>
          {!revoked && (
            <Button
              size="sm"
              onClick={onToggleAvailability}
              icon={target.enabled ? <PauseIcon /> : <PlayIcon />}
            >
              {target.enabled ? t("execenv.pause") : t("execenv.enable")}
            </Button>
          )}
          {!revoked && (
            <Button size="sm" variant="danger" onClick={onRevoke} icon={<BanIcon />}>
              {t("execenv.revoke")}
            </Button>
          )}
          {revoked && (
            <Button size="sm" variant="danger" onClick={onDelete} icon={<TrashIcon />}>
              {t("execenv.delete")}
            </Button>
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
