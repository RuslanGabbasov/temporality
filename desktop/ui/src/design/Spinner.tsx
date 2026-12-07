import { cx } from "./cx";
import { useLocale } from "../i18n";

export interface SpinnerProps {
  /** Текст для скринридеров и подписи рядом с индикатором. */
  label?: string;
  className?: string;
}

export function Spinner({ label, className }: SpinnerProps) {
  const { t } = useLocale();
  return (
    <div className={cx("spinner-row", className)} role="status">
      <span className="spinner" aria-hidden="true" />
      <span className="spinner-label">{label ?? t("common.loading")}</span>
    </div>
  );
}

export interface SkeletonProps {
  lines?: number;
  className?: string;
}

export function Skeleton({ lines = 3, className }: SkeletonProps) {
  return (
    <div className={cx("skeleton", className)} aria-hidden="true">
      {Array.from({ length: lines }, (_, i) => (
        <div key={i} className="skeleton-line" />
      ))}
    </div>
  );
}
