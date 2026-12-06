import type { ReactNode } from "react";

import { cx } from "./cx";

export type BadgeTone = "neutral" | "accent" | "success" | "warning" | "danger" | "info";

export interface BadgeProps {
  tone?: BadgeTone;
  children: ReactNode;
  className?: string;
  /** Точечный индикатор вместо текстового плашка (только точка + label). */
  dot?: boolean;
  title?: string;
}

export function Badge({ tone = "neutral", children, className, dot, title }: BadgeProps) {
  return (
    <span className={cx("badge", `badge--${tone}`, dot && "badge--dot", className)} title={title}>
      {dot && <span className="badge-dot" aria-hidden="true" />}
      {children}
    </span>
  );
}
