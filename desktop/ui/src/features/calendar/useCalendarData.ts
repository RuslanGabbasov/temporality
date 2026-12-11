/**
 * Хук данных календаря: загрузка через API-клиент, сессионные временные блоки,
 * клиентская детекция конфликтов и предложения Supervisor.
 */

import { useCallback, useEffect, useMemo, useState, useSyncExternalStore } from "react";

import type {
  CalendarConflict,
  CalendarEvent,
  PlanningSuggestion,
  Task,
  TimeBlock,
} from "../../api/types";

import { detectConflicts, mergeConflicts } from "./conflicts";
import type { CreateBlockInput, CalendarViewId } from "./model";
import { expandBlock } from "./recurrence";
import {
  type BlockMutationResult,
  type CalendarSnapshot,
  baseBlockId,
  createTimeBlock,
  deleteTimeBlock,
  getCalendarSession,
  loadCalendarData,
  mergeBlocks,
  moveTimeBlock,
  subscribeCalendarSession,
} from "./store";
import { deriveSuggestions, mergeSuggestions, personalSuggestions } from "./suggestions";
import { endOfDay, isSameDay, startOfDay, toIso, viewRange } from "./time";

export interface CalendarData {
  events: CalendarEvent[];
  tasks: Task[];
  /** Базовые блоки сессии, пересекающие видимый диапазон. */
  blocks: TimeBlock[];
  /** Вхождения блоков (серии развёрнуты) в видимом диапазоне. */
  occurrences: TimeBlock[];
  /** Конфликты дня-якоря: данные API приоритетнее клиентской детекции. */
  conflicts: CalendarConflict[];
  /** Предложения Supervisor для дня-якоря. */
  suggestions: PlanningSuggestion[];
  /** Конфликты произвольного дня диапазона (для Week/Month/Agenda). */
  conflictsForDay(day: Date): CalendarConflict[];
  /** Задачи, уже запланированные блоками (скрываются из лотка). */
  scheduledTaskIds: ReadonlySet<string>;
  loading: boolean;
  error: string | null;
  refresh: () => void;
  createBlock: (input: CreateBlockInput) => Promise<BlockMutationResult>;
  moveBlock: (block: TimeBlock, start: Date, end: Date) => Promise<BlockMutationResult>;
  /** Удаление блока (серия целиком); `false` — Core не подтвердил, откат. */
  deleteBlock: (block: TimeBlock) => Promise<boolean>;
  isUnsynced: (id: string) => boolean;
}

export function useCalendarData(view: CalendarViewId, anchor: Date): CalendarData {
  const range = useMemo(() => viewRange(view, anchor), [view, anchor]);
  const [snapshot, setSnapshot] = useState<CalendarSnapshot>({
    events: [],
    tasks: [],
    apiConflicts: [],
    apiSuggestions: [],
    serverBlocks: [],
  });
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [reloadToken, setReloadToken] = useState(0);

  const rangeKey = `${toIso(range.from)}|${toIso(range.to)}`;
  const dayKey = toIso(startOfDay(anchor));

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    loadCalendarData(range, startOfDay(anchor))
      .then((data) => {
        if (cancelled) return;
        setSnapshot(data);
        setError(null);
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        setError(err instanceof Error ? err.message : String(err));
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
    // rangeKey/dayKey — стабильные ключи диапазона и дня-якоря.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [rangeKey, dayKey, reloadToken]);

  const session = useSyncExternalStore(subscribeCalendarSession, getCalendarSession);
  const unsynced = useMemo(() => new Set(session.unsyncedIds), [session.unsyncedIds]);

  // Серверные блоки + сессионная обёртка: блоки сервера переживают перезапуск,
  // сессия поверх — оптимистичные изменения до подтверждения снимка. Удалённые
  // в сессии блоки скрываются и из серверного снимка — до подтверждения Core.
  const allBlocks = useMemo(
    () =>
      mergeBlocks(snapshot.serverBlocks, session.blocks).filter(
        (block) => !session.deletedIds.includes(baseBlockId(block.id)),
      ),
    [snapshot.serverBlocks, session.blocks, session.deletedIds],
  );

  const scheduledTaskIds = useMemo(() => {
    const ids = new Set<string>();
    for (const block of allBlocks) {
      if (block.task_id) ids.add(block.task_id);
    }
    return ids;
  }, [allBlocks]);

  const blocks = useMemo(() => {
    const fromMs = range.from.getTime();
    const toMs = range.to.getTime();
    return allBlocks.filter((block) => {
      const start = new Date(block.start).getTime();
      const end = new Date(block.end).getTime();
      return start < toMs && end > fromMs;
    });
  }, [allBlocks, rangeKey]);

  const occurrences = useMemo(
    () => blocks.flatMap((block) => expandBlock(block, range.from, range.to)),
    [blocks, rangeKey],
  );

  const dayEvents = useMemo(() => {
    const dayStart = startOfDay(anchor).getTime();
    const dayEnd = endOfDay(anchor).getTime();
    return snapshot.events.filter((event) => {
      const start = new Date(event.start).getTime();
      const end = new Date(event.end).getTime();
      return start < dayEnd && end > dayStart;
    });
  }, [snapshot.events, dayKey]);

  const dayOccurrences = useMemo(
    () => occurrences.filter((block) => {
      const start = new Date(block.start).getTime();
      const end = new Date(block.end).getTime();
      const dayStart = startOfDay(anchor).getTime();
      const dayEnd = endOfDay(anchor).getTime();
      return start < dayEnd && end > dayStart;
    }),
    [occurrences, dayKey],
  );

  const conflicts = useMemo(() => {
    const local = detectConflicts({
      day: startOfDay(anchor),
      events: dayEvents,
      blocks: dayOccurrences,
      tasks: snapshot.tasks,
    });
    return mergeConflicts(snapshot.apiConflicts, local);
  }, [dayEvents, dayOccurrences, snapshot.tasks, snapshot.apiConflicts, dayKey]);

  const conflictsForDay = useCallback(
    (day: Date): CalendarConflict[] => {
      if (isSameDay(day, anchor)) return conflicts;
      const dayStart = startOfDay(day).getTime();
      const dayEnd = endOfDay(day).getTime();
      const inDay = (startIso: string, endIso: string): boolean => {
        const start = new Date(startIso).getTime();
        const end = new Date(endIso).getTime();
        return start < dayEnd && end > dayStart;
      };
      return detectConflicts({
        day: startOfDay(day),
        events: snapshot.events.filter((event) => inDay(event.start, event.end)),
        blocks: occurrences.filter((block) => inDay(block.start, block.end)),
        tasks: snapshot.tasks,
      });
    },
    [conflicts, anchor, snapshot.events, snapshot.tasks, occurrences],
  );

  const suggestions = useMemo(() => {
    const local = deriveSuggestions({
      day: startOfDay(anchor),
      tasks: snapshot.tasks,
      events: dayEvents,
      blocks: dayOccurrences,
      conflicts,
    });
    const personal = personalSuggestions({
      day: startOfDay(anchor),
      tasks: snapshot.tasks,
      events: dayEvents,
      blocks: dayOccurrences,
      conflicts,
    });
    return mergeSuggestions(snapshot.apiSuggestions, personal, local).filter(
      (suggestion) => !session.appliedSuggestionIds.includes(suggestion.id),
    );
  }, [snapshot.apiSuggestions, snapshot.tasks, dayEvents, dayOccurrences, conflicts, session.appliedSuggestionIds, dayKey]);

  const refresh = useCallback(() => setReloadToken((token) => token + 1), []);
  const createBlock = useCallback((input: CreateBlockInput) => createTimeBlock(input), []);
  const moveBlock = useCallback(
    (block: TimeBlock, start: Date, end: Date) => moveTimeBlock(block, start, end),
    [],
  );
  const deleteBlock = useCallback((block: TimeBlock) => deleteTimeBlock(block), []);
  const isUnsynced = useCallback((id: string) => unsynced.has(id), [unsynced]);

  return {
    events: snapshot.events,
    tasks: snapshot.tasks,
    blocks,
    occurrences,
    conflicts,
    suggestions,
    conflictsForDay,
    scheduledTaskIds,
    loading,
    error,
    refresh,
    createBlock,
    moveBlock,
    deleteBlock,
    isUnsynced,
  };
}
