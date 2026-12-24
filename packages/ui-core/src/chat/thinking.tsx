/**
 * ThinkingBlock — компактный прогресс размышлений модели (§5.3 UI Updates):
 * одна строка «💭 [суть] · N с» с раскрытием до полного текста рассуждения.
 * Пока модель думает, заголовок живёт дайджестом (thinking digest, механизм C
 * — эфемерная суть размышлений на языке пользователя от kernel-воркера);
 * без дайджеста показывается нейтральное название. Детали — по клику: полный
 * reasoning хода из журнала.
 */

import { useState, type ReactNode } from "react";

export interface ThinkingBlockLabels {
  /** Нейтральное название («Размышление») — когда дайджеста нет. */
  title: string;
  /** Подпись секунд: « · {{seconds}} с». */
  seconds: (seconds: number) => string;
}

export interface ThinkingBlockProps {
  /** Эфемерная суть размышлений (thinking_label из token_stream). */
  label?: string;
  /** Полный текст рассуждений хода — содержимое раскрытия. */
  reasoning?: string;
  /** Сколько секунд модель думает (live) или думала (завершённый ход). */
  seconds?: number;
  /** Идёт генерация: заголовок помечается живой точкой. */
  live?: boolean;
  /** Управляемое раскрытие (неуправляемое — useState внутри). */
  open?: boolean;
  onToggle?: () => void;
  labels: ThinkingBlockLabels;
}

export function ThinkingBlock({ label, reasoning, seconds, live, open, onToggle, labels }: ThinkingBlockProps): ReactNode | null {
  const [ownOpen, setOwnOpen] = useState(false);
  const expanded = open ?? ownOpen;
  const toggle = () => {
    if (onToggle !== undefined) {
      onToggle();
      return;
    }
    setOwnOpen((prev) => !prev);
  };
  const text = (reasoning ?? "").trim();
  if (text === "" && (label ?? "") === "") return null;
  const head = label !== undefined && label !== "" ? label : labels.title;
  return (
    <div className={`thinking-block${live ? " thinking-block--live" : ""}${expanded ? " thinking-block--open" : ""}`}>
      <button
        type="button"
        className="thinking-block__head"
        aria-expanded={expanded}
        onClick={toggle}
        disabled={text === ""}
      >
        <span className="thinking-block__dot" aria-hidden="true" />
        <span className="thinking-block__label">{head}</span>
        {seconds !== undefined && seconds > 0 && (
          <span className="thinking-block__time">{labels.seconds(seconds)}</span>
        )}
        <span className="thinking-block__chevron" aria-hidden="true">
          {expanded ? "▾" : "▸"}
        </span>
      </button>
      {expanded && text !== "" && (
        <div className="thinking-block__body">{text}</div>
      )}
    </div>
  );
}
