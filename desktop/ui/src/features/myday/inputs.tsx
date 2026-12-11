/**
 * Продуманные поля ввода задачи (перенос EstimateInput/DateInput из веба,
 * §3.2): длительность текстом («1ч 30м», «1:30») и дата словами («завтра»,
 * «25 дек») с превью, как поле поняло ввод. Невалидный текст не перетирает
 * значение — только красная рамка.
 */

import { useState, type ReactNode } from "react";

import { useLocale } from "../../i18n";
import { COMMON_ESTIMATES, formatDurationInput, formatHM, parseEstimateMinutes } from "./estimate";
import { describeDate, formatDateTimeInput, parseDateInput } from "./dateInput";

function Field({
  label,
  hint,
  invalid,
  errorText,
  children,
}: {
  label: string;
  hint?: string;
  invalid?: boolean;
  errorText: string;
  children: ReactNode;
}) {
  return (
    <label className="field-tile">
      <span className="field-tile__label">{label}</span>
      {children}
      {invalid ? (
        <span className="field-tile__hint field-tile__hint--error">{errorText}</span>
      ) : hint !== undefined ? (
        <span className="field-tile__hint">{hint}</span>
      ) : null}
    </label>
  );
}

export interface EstimateInputProps {
  value?: number;
  label?: string;
  onCommit: (minutes: number | undefined) => void;
}

export function EstimateInput({ value, label, onCommit }: EstimateInputProps) {
  const { t } = useLocale();
  const [text, setText] = useState(() => (value !== undefined ? formatDurationInput(value) : ""));
  const [open, setOpen] = useState(false);
  const parsed = parseEstimateMinutes(text);
  const invalid = text.trim() !== "" && parsed === null;

  const commit = (): void => {
    setOpen(false);
    if (text.trim() === "") {
      onCommit(undefined);
      return;
    }
    if (parsed === null) return;
    setText(formatDurationInput(parsed));
    onCommit(parsed);
  };

  return (
    <Field
      label={label ?? t("myday.fieldEstimate")}
      hint={parsed !== null ? `≈ ${formatHM(parsed)}` : undefined}
      invalid={invalid}
      errorText={t("myday.estimateInvalid")}
    >
      <div className="field-tile__control">
        <input
          value={text}
          placeholder={t("myday.estimatePh")}
          onChange={(event) => setText(event.target.value)}
          onFocus={() => setOpen(true)}
          onBlur={commit}
          onKeyDown={(event) => {
            if (event.key === "Enter") {
              event.preventDefault();
              commit();
            }
            if (event.key === "Escape") setOpen(false);
          }}
        />
        {open && (
          <ul className="field-tile__menu">
            {COMMON_ESTIMATES.map((minutes) => (
              <li key={minutes}>
                <button
                  type="button"
                  onMouseDown={(event) => event.preventDefault()}
                  onClick={() => {
                    setText(formatDurationInput(minutes));
                    onCommit(minutes);
                    setOpen(false);
                  }}
                >
                  {formatDurationInput(minutes)} · {formatHM(minutes)}
                </button>
              </li>
            ))}
          </ul>
        )}
      </div>
    </Field>
  );
}

export interface DateFieldProps {
  value?: string;
  label?: string;
  onCommit: (iso: string | undefined) => void;
}

export function DateField({ value, label, onCommit }: DateFieldProps) {
  const { t } = useLocale();
  const [text, setText] = useState(() => (value !== undefined ? formatDateTimeInput(value) : ""));
  const parsed = parseDateInput(text);
  const invalid = text.trim() !== "" && parsed === null;

  const commit = (): void => {
    if (text.trim() === "") {
      onCommit(undefined);
      return;
    }
    if (parsed === null) return;
    setText(formatDateTimeInput(parsed));
    onCommit(parsed);
  };

  return (
    <Field
      label={label ?? t("myday.fieldDue")}
      hint={parsed !== null ? describeDate(parsed) : undefined}
      invalid={invalid}
      errorText={t("myday.dateInvalid")}
    >
      <div className="field-tile__control">
        <input
          value={text}
          placeholder={t("myday.datePh")}
          onChange={(event) => setText(event.target.value)}
          onBlur={commit}
          onKeyDown={(event) => {
            if (event.key === "Enter") {
              event.preventDefault();
              commit();
            }
          }}
        />
        {text !== "" && (
          <button
            type="button"
            className="field-tile__clear"
            title={t("myday.fieldClear")}
            onMouseDown={(event) => event.preventDefault()}
            onClick={() => {
              setText("");
              onCommit(undefined);
            }}
          >
            ✕
          </button>
        )}
      </div>
    </Field>
  );
}
