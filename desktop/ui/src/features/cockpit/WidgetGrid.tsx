/**
 * Сетка виджетов Cockpit (§12.3): перетаскивание и изменение размера
 * нативными HTML5/pointer-событиями, без сторонних библиотек.
 */

import { useCallback, useRef, useState } from "react";
import type { PointerEvent as ReactPointerEvent } from "react";

import type { WidgetPosition, WidgetSpec } from "../../api/types";
import { Badge, Button, Select } from "../../design";
import { GRID_COLUMNS, MIN_WIDGET_H, MIN_WIDGET_W, clampPosition, overlaps, type GridItem } from "./grid";
import { renderWidgetBody } from "./widgetViews";
import { ErrorBoundary } from "../../app/ErrorBoundary";
import type { CockpitData } from "./widgetData";
import { useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";

const CELL_H = 104;
const GAP = 12;

const REFRESH_OPTIONS: Array<{ value: string; labelKey: MessageKey }> = [
  { value: "15", labelKey: "cockpit.refreshShort15" },
  { value: "30", labelKey: "cockpit.refreshShort30" },
  { value: "60", labelKey: "cockpit.refreshShort60" },
  { value: "300", labelKey: "cockpit.refreshShort300" },
  { value: "0", labelKey: "cockpit.refreshShortEvents" },
];

export interface WidgetGridProps {
  widgets: WidgetSpec[];
  data: CockpitData;
  now: Date;
  editing: boolean;
  onPlace: (widgetId: string, position: WidgetPosition) => void;
  onRemove: (widgetId: string) => void;
  onToggleExtension: (widgetId: string, enabled: boolean) => void;
  onRefreshSeconds: (widgetId: string, refreshSeconds: number) => void;
}

export function WidgetGrid({
  widgets,
  data,
  now,
  editing,
  onPlace,
  onRemove,
  onToggleExtension,
  onRefreshSeconds,
}: WidgetGridProps) {
  const { t } = useLocale();
  const containerRef = useRef<HTMLDivElement | null>(null);
  const [dragId, setDragId] = useState<string | null>(null);
  const [resizePreview, setResizePreview] = useState<{ id: string; w: number; h: number } | null>(null);

  const cellMetrics = useCallback(() => {
    const rect = containerRef.current?.getBoundingClientRect();
    const width = rect?.width ?? 960;
    return { cellW: width / GRID_COLUMNS, rect };
  }, []);

  const dropAt = useCallback(
    (widget: WidgetSpec, clientX: number, clientY: number) => {
      const { rect, cellW } = cellMetrics();
      const left = (rect?.left ?? 0) + window.scrollX;
      const top = (rect?.top ?? 0) + window.scrollY;
      const x = Math.floor((clientX + window.scrollX - left) / (cellW + GAP));
      const y = Math.floor((clientY + window.scrollY - top) / (CELL_H + GAP));
      const position = clampPosition({
        ...(widget.position ?? { x: 0, y: 0, w: 4, h: 2 }),
        x: Math.max(0, x),
        y: Math.max(0, y),
      });
      onPlace(widget.id, position);
    },
    [cellMetrics, onPlace],
  );

  const startResize = useCallback(
    (widget: WidgetSpec, event: ReactPointerEvent<HTMLDivElement>) => {
      event.preventDefault();
      event.stopPropagation();
      const startX = event.clientX;
      const startY = event.clientY;
      const start = widget.position ?? { x: 0, y: 0, w: 4, h: 2 };
      const { cellW } = cellMetrics();
      let next = { w: start.w, h: start.h };

      const onMove = (move: PointerEvent) => {
        const w = Math.min(
          GRID_COLUMNS,
          Math.max(2, start.w + Math.round((move.clientX - startX) / (cellW + GAP))),
        );
        const h = Math.min(8, Math.max(1, start.h + Math.round((move.clientY - startY) / (CELL_H + GAP))));
        next = { w, h };
        setResizePreview({ id: widget.id, w, h });
      };
      const onUp = () => {
        window.removeEventListener("pointermove", onMove);
        window.removeEventListener("pointerup", onUp);
        setResizePreview(null);
        onPlace(widget.id, clampPosition({ ...start, ...next }));
      };
      window.addEventListener("pointermove", onMove);
      window.addEventListener("pointerup", onUp);
    },
    [cellMetrics, onPlace],
  );

  return (
    <div
      ref={containerRef}
      className={`cockpit-grid${editing ? " cockpit-grid--editing" : ""}`}
      style={{ gridAutoRows: `${CELL_H}px`, gap: GAP }}
      onDragOver={(event) => {
        if (editing) {
          // WebKit (macOS) не принимает дроп без явного dropEffect — без него
          // курсор «возвращает» виджет на место.
          event.dataTransfer.dropEffect = "move";
          event.preventDefault();
        }
      }}
      onDrop={(event) => {
        if (!editing) return;
        event.preventDefault();
        const id = event.dataTransfer.getData("text/plain");
        const widget = widgets.find((candidate) => candidate.id === id);
        if (widget !== undefined) {
          dropAt(widget, event.clientX, event.clientY);
        }
        setDragId(null);
      }}
    >
      {widgets.map((widget) => {
        const position = clampPosition(widget.position ?? { x: 0, y: 0, w: 4, h: 2 });
        const preview = resizePreview?.id === widget.id ? resizePreview : null;
        return (
          <section
            key={widget.id}
            className={`cockpit-widget${dragId === widget.id ? " cockpit-widget--dragging" : ""}`}
            style={{
              gridColumn: `${position.x + 1} / span ${preview?.w ?? position.w}`,
              gridRow: `${position.y + 1} / span ${preview?.h ?? position.h}`,
            }}
            draggable={editing}
            onDragStart={(event) => {
              event.dataTransfer.setData("text/plain", widget.id);
              event.dataTransfer.effectAllowed = "move";
              setDragId(widget.id);
            }}
            onDragEnd={() => setDragId(null)}
          >
            <header
              className="cockpit-widget-header"
            >
              <span className="cockpit-widget-title">{widget.title}</span>
              {(widget.granted_capabilities ?? []).length > 0 && (
                <Badge tone="accent">{(widget.granted_capabilities ?? []).length} capabilities</Badge>
              )}
              {widget.category === "extension" && (
                <Badge tone="info">
                  {((widget.config.manifest as { version?: string } | undefined)?.version ?? "ext")}
                </Badge>
              )}
              {editing && (
                <span className="cockpit-widget-actions">
                  <Select
                    value={String(widget.refresh_seconds)}
                    options={REFRESH_OPTIONS.map((option) => ({ value: option.value, label: t(option.labelKey) }))}
                    onValueChange={(value) => onRefreshSeconds(widget.id, Number(value))}
                    className="cockpit-refresh-select"
                  />
                  <Button size="sm" variant="ghost" onClick={() => onRemove(widget.id)} title={t("cockpit.deleteWidget")}>
                    ✕
                  </Button>
                </span>
              )}
            </header>
            <div className="cockpit-widget-body">
              <ErrorBoundary scope={widget.title}>
                {renderWidgetBody(widget, data, now, (enabled) => onToggleExtension(widget.id, enabled))}
              </ErrorBoundary>
            </div>
            {editing && (
              <div
                className="cockpit-resize-handle"
                role="presentation"
                onPointerDown={(event) => startResize(widget, event)}
              />
            )}
          </section>
        );
      })}
    </div>
  );
}

/** Позиция нового виджета: первая свободная строка снизу. */
export function nextFreePosition(
  items: GridItem[],
  size: { w: number; h: number },
): WidgetPosition {
  const w = Math.min(Math.max(size.w, MIN_WIDGET_W), GRID_COLUMNS);
  const h = Math.max(size.h, MIN_WIDGET_H);
  // Первое свободное место слева направо и сверху вниз: виджеты встают в
  // несколько колонок, а не вертикальной лентой в первую.
  const bottom = items.reduce((max, item) => Math.max(max, item.position.y + item.position.h), 0);
  for (let y = 0; y <= bottom; y += 1) {
    for (let x = 0; x + w <= GRID_COLUMNS; x += 1) {
      const candidate = { x, y, w, h };
      if (items.every((item) => !overlaps(item.position, candidate))) {
        return clampPosition(candidate);
      }
    }
  }
  return clampPosition({ x: 0, y: bottom, w, h });
}
