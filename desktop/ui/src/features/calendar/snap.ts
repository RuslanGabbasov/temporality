/**
 * Привязка к сетке (snap) и длительности временных блоков (§4.4).
 * Шаг сетки — 5 или 15 минут; чистые функции, покрываются vitest (snap.test.ts).
 */

import { minutesOfDay, dateAtMinutes } from "./time";

export type SnapStep = 5 | 15;

export const SNAP_STEPS: readonly SnapStep[] = [5, 15];

export const MIN_BLOCK_MINUTES = 15;
export const MAX_BLOCK_MINUTES = 12 * 60;
export const DEFAULT_BLOCK_MINUTES = 60;

export function isSnapStep(value: number): value is SnapStep {
  return value === 5 || value === 15;
}

/** Ближайшая сетка шага `step` (минуты от полуночи). */
export function snapMinutes(minutes: number, step: SnapStep): number {
  return Math.round(minutes / step) * step;
}

/** Привязка даты к сетке шага `step` (в пределах локального дня). */
export function snapDate(date: Date, step: SnapStep): Date {
  return dateAtMinutes(date, snapMinutes(minutesOfDay(date), step));
}

/** Длительность в допустимых границах. */
export function clampDuration(
  minutes: number,
  min: number = MIN_BLOCK_MINUTES,
  max: number = MAX_BLOCK_MINUTES,
): number {
  return Math.min(max, Math.max(min, Math.round(minutes)));
}

/**
 * Длительность между началом и предложенным концом: конец привязывается к сетке,
 * результат ограничивается минимальной и максимальной длительностью.
 */
export function snapDuration(start: Date, proposedEnd: Date, step: SnapStep): number {
  const rawMinutes = (proposedEnd.getTime() - start.getTime()) / 60_000;
  return clampDuration(snapMinutes(rawMinutes, step));
}

/**
 * Перевод смещения курсора (px) в минуты с привязкой к сетке.
 * Используется при перетаскивании и изменении размера блока мышью.
 */
export function deltaToMinutes(deltaPx: number, pxPerHour: number, step: SnapStep): number {
  const minutes = (deltaPx / pxPerHour) * 60;
  return snapMinutes(minutes, step);
}

/** Конец блока по началу и длительности. */
export function endFromDuration(start: Date, minutes: number): Date {
  return dateAtMinutes(start, minutesOfDay(start) + clampDuration(minutes));
}

/**
 * Размещение блока по точке дропа: начало привязывается к сетке и не выходит
 * за сутки, конец — начало + длительность, не дальше полуночи. Общая математика
 * для дропов в WeekView (лоток задач и перенос существующего блока).
 */
export function blockDropPlacement(
  rawStartMin: number,
  durationMinutes: number,
  step: SnapStep = 15,
): { startMin: number; endMin: number } {
  const startMin = Math.max(0, Math.min(24 * 60 - MIN_BLOCK_MINUTES, snapMinutes(rawStartMin, step)));
  const endMin = Math.min(24 * 60, startMin + Math.max(MIN_BLOCK_MINUTES, durationMinutes));
  return { startMin, endMin };
}
