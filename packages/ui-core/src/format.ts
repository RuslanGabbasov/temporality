/**
 * Общее форматирование клиентов: длительности, счётчики токенов, формы
 * множественного числа. Перенесено из веб-клиента без изменения поведения
 * (эталон — debugger/src/eventSummary.ts и debugger/src/i18n.tsx).
 */

/** Инъекция локализации: приложения передают свою функцию перевода. */
export type TranslateFn = (key: string, vars?: Record<string, string>) => string;

/** Форма множественного числа для count (ru: one/few/other, en: one/other). */
export function pluralT(
  t: (key: string, vars?: Record<string, string>) => string,
  locale: string,
  key: string,
  count: number,
  vars?: Record<string, string>,
): string {
  const n = Math.abs(count);
  let suffix: "one" | "few" | "other";
  if (locale === "ru") {
    const mod10 = n % 10,
      mod100 = n % 100;
    suffix =
      mod10 === 1 && mod100 !== 11
        ? "one"
        : mod10 >= 2 && mod10 <= 4 && (mod100 < 10 || mod100 >= 20)
          ? "few"
          : "other";
  } else {
    suffix = n === 1 ? "one" : "other";
  }
  return t(`${key}_${suffix}`, { ...vars, count: String(count) });
}

/**
 * Compact human duration for budget tiles: 2h 5m / 4m 30s / 12s / 900ms —
 * units ride the active locale when a translate fn is given («2ч 5м»);
 * without one the English abbreviations stay (tests, logs).
 */
export function formatDuration(ms: number, t?: TranslateFn): string {
  const unit = (key: string, fallback: string) => {
    if (!t) return fallback;
    const label = t(key);
    return label !== key ? label : fallback;
  };
  if (!Number.isFinite(ms) || ms <= 0) return `0${unit("runs.time.s", "s")}`;
  if (ms < 1000) return `${Math.round(ms)}${unit("runs.time.ms", "ms")}`;
  const totalSeconds = Math.floor(ms / 1000);
  const d = Math.floor(totalSeconds / 86400);
  const h = Math.floor((totalSeconds % 86400) / 3600);
  const m = Math.floor((totalSeconds % 3600) / 60);
  const s = totalSeconds % 60;
  // Day-scale work (a long-lived project's totals) reads as «сутки», not as
  // four-digit hour counts.
  if (d > 0) {
    return h > 0
      ? `${d}${unit("runs.time.d", "d")} ${h}${unit("runs.time.h", "h")}`
      : `${d}${unit("runs.time.d", "d")}`;
  }
  if (h > 0) {
    return m > 0
      ? `${h}${unit("runs.time.h", "h")} ${m}${unit("runs.time.m", "m")}`
      : `${h}${unit("runs.time.h", "h")}`;
  }
  if (m > 0) {
    return s > 0
      ? `${m}${unit("runs.time.m", "m")} ${s}${unit("runs.time.s", "s")}`
      : `${m}${unit("runs.time.m", "m")}`;
  }
  return `${s}${unit("runs.time.s", "s")}`;
}

/** Compact token count for trace lines: 980 stays, 1248 → 1.2k, 10000 → 10k. */
export function compactTokens(n: number): string {
  if (n < 1000) return String(n);
  const k = Math.round(n / 100) / 10;
  return `${k}k`;
}
