import { useId } from "react";
import type { InputHTMLAttributes, ReactNode } from "react";

import { cx } from "./cx";

export interface InputProps extends Omit<InputHTMLAttributes<HTMLInputElement>, "onChange"> {
  label?: ReactNode;
  hint?: ReactNode;
  error?: ReactNode;
  /** Значение вместо onChange со строкой. */
  onValueChange?: (value: string) => void;
  className?: string;
  inputClassName?: string;
}

export function Input({
  label,
  hint,
  error,
  onValueChange,
  className,
  inputClassName,
  id,
  ...rest
}: InputProps) {
  const autoId = useId();
  const inputId = id ?? autoId;
  const hintId = `${inputId}-hint`;
  const errorId = `${inputId}-error`;

  return (
    <div className={cx("field", error !== undefined && "field--error", className)}>
      {label !== undefined && (
        <label className="field-label" htmlFor={inputId}>
          {label}
        </label>
      )}
      <input
        id={inputId}
        className={cx("input", inputClassName)}
        onChange={(e) => onValueChange?.(e.target.value)}
        aria-invalid={error !== undefined || undefined}
        aria-describedby={
          [hint !== undefined ? hintId : null, error !== undefined ? errorId : null]
            .filter(Boolean)
            .join(" ") || undefined
        }
        {...rest}
      />
      {hint !== undefined && error === undefined && (
        <div className="field-hint" id={hintId}>
          {hint}
        </div>
      )}
      {error !== undefined && (
        <div className="field-error" id={errorId}>
          {error}
        </div>
      )}
    </div>
  );
}
