/**
 * Оценка длительности (перенос EstimateInput из веба, §3.2): «1ч 30м»,
 * «90», «1:30», «1.5h» — всё сводится к минутам; ввод парсится живьём и
 * показывает, как поле его поняло («≈ 1:30»).
 */

/** Частые значения для быстрого выбора (минуты). */
export const COMMON_ESTIMATES = [15, 30, 45, 60, 90, 120, 180, 240];

const CLOCK_RE = /^(\d{1,2}):(\d{1,2})$/;
const UNIT_RE = /(\d+(?:\.\d+)?)\s*(hours?|час(?:а|ов)?|mins?|мин(?:ут[аы]?)?|h|ч|m|м)/giu;

/** Разбор введённой длительности в минуты; null — текст не распознан. */
export function parseEstimateMinutes(raw: string): number | null {
  const text = raw.trim().toLowerCase().replace(/,/g, ".");
  if (text === "") return null;

  const clock = CLOCK_RE.exec(text);
  if (clock !== null) {
    const hours = Number(clock[1]);
    const minutes = Number(clock[2]);
    return minutes < 60 ? hours * 60 + minutes : null;
  }

  let total = 0;
  let matched = false;
  for (const match of text.matchAll(UNIT_RE)) {
    matched = true;
    const value = Number(match[1]);
    const isHours = /^(h|ч|hours?|час)/.test(match[2]);
    total += isHours ? Math.round(value * 60) : Math.round(value);
  }
  if (matched) {
    // Хвост должен быть только разделителями: «30м кота» — не оценка.
    const rest = text.replace(UNIT_RE, "").replace(/[\s,+и&]+/g, "");
    return rest === "" && total > 0 ? total : null;
  }
  return /^\d+$/.test(text) && Number(text) > 0 ? Number(text) : null;
}

/** «1:30» — как поле поняло ввод. */
export function formatHM(minutes: number): string {
  const hours = Math.floor(minutes / 60);
  const mins = minutes % 60;
  return `${hours}:${String(mins).padStart(2, "0")}`;
}

/** Нормализованный ввод: «1ч 30м» / «45м». */
export function formatDurationInput(minutes: number): string {
  const hours = Math.floor(minutes / 60);
  const mins = minutes % 60;
  if (hours > 0 && mins > 0) return `${hours}ч ${mins}м`;
  if (hours > 0) return `${hours}ч`;
  return `${mins}м`;
}
