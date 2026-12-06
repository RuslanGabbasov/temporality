import type { ReactNode } from "react";

import { cx } from "./cx";

export interface CardProps {
  title?: ReactNode;
  /** Элементы в правой части заголовка (кнопки действий). */
  actions?: ReactNode;
  /** Подзаголовок / вторичная строка заголовка. */
  subtitle?: ReactNode;
  children?: ReactNode;
  className?: string;
  /** Внутренние отступы контента (по умолчанию включены). */
  padded?: boolean;
  onClick?: () => void;
  selected?: boolean;
}

export function Card({
  title,
  actions,
  subtitle,
  children,
  className,
  padded = true,
  onClick,
  selected,
}: CardProps) {
  const interactive = typeof onClick === "function";
  return (
    <div
      className={cx(
        "card",
        padded && "card--padded",
        interactive && "card--interactive",
        selected && "card--selected",
        className,
      )}
      onClick={onClick}
    >
      {(title !== undefined || actions !== undefined) && (
        <div className="card-header">
          <div className="card-header-text">
            {title !== undefined && <div className="card-title">{title}</div>}
            {subtitle !== undefined && <div className="card-subtitle">{subtitle}</div>}
          </div>
          {actions !== undefined && <div className="card-actions">{actions}</div>}
        </div>
      )}
      {children}
    </div>
  );
}
