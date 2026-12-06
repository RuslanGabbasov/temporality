import type { ReactNode } from "react";

import { cx } from "./cx";

export interface ToggleProps {
  checked: boolean;
  onChange: (checked: boolean) => void;
  label?: ReactNode;
  hint?: ReactNode;
  disabled?: boolean;
  className?: string;
  id?: string;
}

/** Переключатель (role="switch") — клавиши Space/Enter работают нативно. */
export function Toggle({ checked, onChange, label, hint, disabled, className, id }: ToggleProps) {
  return (
    <div className={cx("toggle-row", className)}>
      <button
        type="button"
        id={id}
        role="switch"
        aria-checked={checked}
        aria-label={typeof label === "string" ? label : undefined}
        className={cx("toggle", checked && "toggle--on")}
        disabled={disabled}
        onClick={() => onChange(!checked)}
      >
        <span className="toggle-knob" aria-hidden="true" />
      </button>
      {(label !== undefined || hint !== undefined) && (
        <div className="toggle-text">
          {label !== undefined && <div className="toggle-label">{label}</div>}
          {hint !== undefined && <div className="field-hint">{hint}</div>}
        </div>
      )}
    </div>
  );
}
