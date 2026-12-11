/**
 * Дата текстом (перенос DateInput из веба, §3.2): локальный формат
 * ДД.ММ.ГГГГ, ISO и натуральные слова («завтра», «через 3 дня», «в пятницу»,
 * «25 дек») с превью «как поле поняло ввод». Время — «18:00» или «в 15:00»;
 * дата без времени получает конвенцию 18:00 (как в вебе).
 */

const DAY_MS = 86_400_000;

const MONTHS: Array<[string, number]> = [
  ["янв", 1],
  ["фев", 2],
  ["мар", 3],
  ["апр", 4],
  ["мая", 5],
  ["май", 5],
  ["июн", 6],
  ["июл", 7],
  ["авг", 8],
  ["сен", 9],
  ["окт", 10],
  ["ноя", 11],
  ["дек", 12],
  ["jan", 1],
  ["feb", 2],
  ["mar", 3],
  ["apr", 4],
  ["may", 5],
  ["jun", 6],
  ["jul", 7],
  ["aug", 8],
  ["sep", 9],
  ["oct", 10],
  ["nov", 11],
  ["dec", 12],
];

const WEEKDAYS = [
  ["воскрес", "sunday"],
  ["понедельн", "monday"],
  ["вторник", "tuesday"],
  ["сред", "wednesday"],
  ["четверг", "thursday"],
  ["пятниц", "friday"],
  ["суббот", "saturday"],
];

const TIME_RE = /(?:^|\s)(?:в\s+)?(\d{1,2}):(\d{2})$/;
const DMY_RE = /^(\d{1,2})[./](\d{1,2})(?:[./](\d{2,4}))?$/;
const ISO_RE = /^(\d{4})-(\d{2})-(\d{2})$/;
const DAY_WORD_RE = /^(сегодня|завтра|послезавтра|вчера|today|tomorrow|yesterday)$/;
const IN_RE = /^через\s+(?:(\d+)\s+)?(дн|дней|дня|недел|недель|нед|мес|месяц|месяцев|day|days|week|weeks|month|months)/;

function atTime(base: Date, hours: number, minutes: number): Date {
  return new Date(base.getFullYear(), base.getMonth(), base.getDate(), hours, minutes);
}

/**
 * Разбор введённой даты в ISO-момент (локальное время); null — не распознано.
 * Дата без времени получает время 18:00 (конвенция веб-формы).
 */
export function parseDateInput(raw: string, now: Date = new Date()): string | null {
  const text = raw.trim().toLowerCase().replace(/ё/g, "е");
  if (text === "") return null;

  let hours = 18;
  let minutes = 0;
  let datePart = text;
  const time = TIME_RE.exec(text);
  if (time !== null) {
    hours = Number(time[1]);
    minutes = Number(time[2]);
    if (hours > 23 || minutes > 59) return null;
    datePart = text.slice(0, time.index).trim();
    if (datePart === "") datePart = "сегодня";
  }

  const apply = (date: Date): string => atTime(date, hours, minutes).toISOString();

  const dayWord = DAY_WORD_RE.exec(datePart);
  if (dayWord !== null) {
    const offsets: Record<string, number> = {
      сегодня: 0,
      завтра: 1,
      послезавтра: 2,
      вчера: -1,
      today: 0,
      tomorrow: 1,
      yesterday: -1,
    };
    return apply(new Date(now.getTime() + offsets[dayWord[1]]! * DAY_MS));
  }

  const inMatch = IN_RE.exec(datePart);
  if (inMatch !== null) {
    const n = inMatch[1] !== undefined ? Number(inMatch[1]) : 1;
    const unit = inMatch[2]!;
    const days = /^(дн|day)/.test(unit) ? n : /^(недел|нед|week)/.test(unit) ? n * 7 : n * 30;
    return apply(new Date(now.getTime() + days * DAY_MS));
  }

  const dmy = DMY_RE.exec(datePart);
  if (dmy !== null) {
    const day = Number(dmy[1]);
    const month = Number(dmy[2]);
    if (day < 1 || day > 31 || month < 1 || month > 12) return null;
    let year = dmy[3] !== undefined ? Number(dmy[3]) : now.getFullYear();
    if (year < 100) year += 2000;
    const candidate = new Date(year, month - 1, day);
    if (candidate.getMonth() !== month - 1) return null;
    if (dmy[3] === undefined && candidate.getTime() < now.getTime() - DAY_MS) {
      candidate.setFullYear(candidate.getFullYear() + 1);
    }
    return apply(candidate);
  }

  const iso = ISO_RE.exec(datePart);
  if (iso !== null) {
    return apply(new Date(Number(iso[1]), Number(iso[2]) - 1, Number(iso[3])));
  }

  for (let day = 0; day < WEEKDAYS.length; day += 1) {
    const [ru, en] = WEEKDAYS[day]!;
    if (datePart.includes(ru) || datePart.includes(en)) {
      const base = atTime(now, hours, minutes);
      const delta = (day - base.getDay() + 7) % 7;
      return new Date(base.getTime() + delta * DAY_MS).toISOString();
    }
  }

  for (const [stem, month] of MONTHS) {
    if (!datePart.includes(stem)) continue;
    const numbers = datePart.match(/\d{1,2}/g);
    if (numbers === null) return null;
    const day = Number(numbers[0]);
    if (day < 1 || day > 31) return null;
    const year = numbers.length > 1 ? 2000 + Number(numbers[1]) : now.getFullYear();
    const candidate = new Date(year, month - 1, day);
    if (candidate.getMonth() !== month - 1) return null;
    if (numbers.length === 1 && candidate.getTime() < now.getTime() - DAY_MS) {
      candidate.setFullYear(candidate.getFullYear() + 1);
    }
    return apply(candidate);
  }

  return null;
}

/** Превью: «сегодня», «завтра», «пт, 5 дек» (+ время). */
export function describeDate(iso: string, now: Date = new Date()): string {
  const date = new Date(iso);
  const days = Math.round(
    (atTime(date, 0, 0).getTime() - atTime(now, 0, 0).getTime()) / DAY_MS,
  );
  const words: Record<number, string> = { [-1]: "вчера", 0: "сегодня", 1: "завтра", 2: "послезавтра" };
  const day =
    words[days] ??
    date.toLocaleDateString("ru-RU", { weekday: "short", day: "numeric", month: "short" });
  return `${day} · ${String(date.getHours()).padStart(2, "0")}:${String(date.getMinutes()).padStart(2, "0")}`;
}

/** Нормализованный текст поля: «10.12.2026 18:00». */
export function formatDateTimeInput(iso: string): string {
  const date = new Date(iso);
  const day = String(date.getDate()).padStart(2, "0");
  const month = String(date.getMonth() + 1).padStart(2, "0");
  return `${day}.${month}.${date.getFullYear()} ${String(date.getHours()).padStart(2, "0")}:${String(date.getMinutes()).padStart(2, "0")}`;
}
