import type { ReactNode } from "react";

import { cx } from "./cx";

export interface EmptyStateProps {
  title: ReactNode;
  description?: ReactNode;
  action?: ReactNode;
  icon?: ReactNode;
  className?: string;
  /** Компактное представление для узких секций. */
  compact?: boolean;
}

export function EmptyState({ title, description, action, icon, className, compact }: EmptyStateProps) {
  return (
    <div className={cx("empty-state", compact && "empty-state--compact", className)}>
      {icon !== undefined && (
        <div className="empty-state-icon" aria-hidden="true">
          {icon}
        </div>
      )}
      <div className="empty-state-title">{title}</div>
      {description !== undefined && <div className="empty-state-description">{description}</div>}
      {action !== undefined && <div className="empty-state-action">{action}</div>}
    </div>
  );
}
