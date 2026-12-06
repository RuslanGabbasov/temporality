import { useEffect, useId, useRef, useState } from "react";
import type { ReactNode } from "react";

import { cx } from "./cx";

export interface TooltipProps {
  label: ReactNode;
  children: ReactNode;
  placement?: "top" | "bottom";
  className?: string;
}

/** Подсказка по наведению и фокусу с клавиатуры (§18.4: контекстное отображение). */
export function Tooltip({ label, children, placement = "top", className }: TooltipProps) {
  const [open, setOpen] = useState(false);
  const timerRef = useRef<number | undefined>(undefined);
  const id = useId();

  useEffect(() => () => globalThis.clearTimeout?.(timerRef.current), []);

  const show = () => {
    globalThis.clearTimeout?.(timerRef.current);
    timerRef.current = globalThis.setTimeout?.(() => setOpen(true), 250);
  };
  const hide = () => {
    globalThis.clearTimeout?.(timerRef.current);
    setOpen(false);
  };

  return (
    <span
      className={cx("tooltip-wrap", className)}
      onMouseEnter={show}
      onMouseLeave={hide}
      onFocusCapture={show}
      onBlurCapture={hide}
      onKeyDown={(e) => {
        if (e.key === "Escape") hide();
      }}
      aria-describedby={open ? id : undefined}
    >
      {children}
      {open && (
        <span role="tooltip" id={id} className={cx("tooltip", `tooltip--${placement}`)}>
          {label}
        </span>
      )}
    </span>
  );
}
