/**
 * Диалог добавления виджетов (§12.3): каталог, настройка обновления,
 * установка расширений только с явным согласием (§12.4), свои представления.
 */

import { useMemo, useState } from "react";

import type { WidgetCategory, WidgetSpec } from "../../api/types";
import { Badge, Button, Card, Input, Modal, Select, Toggle } from "../../design";
import { CATEGORY_LABELS, WIDGET_CATALOG, widgetIdFor, type WidgetCatalogEntry } from "./catalog";
import { ExtensionScriptError, validateProgram, type ExtensionWidgetConfig } from "./extensionEngine";
import { nextFreePosition } from "./WidgetGrid";
import type { GridItem } from "./grid";

const REFRESH_OPTIONS = [
  { value: "15", label: "Обновлять каждые 15 сек" },
  { value: "30", label: "Обновлять каждые 30 сек" },
  { value: "60", label: "Обновлять каждую минуту" },
  { value: "300", label: "Обновлять каждые 5 минут" },
  { value: "0", label: "Только по событиям" },
];

const CATEGORY_ORDER: WidgetCategory[] = ["personal", "team", "agents", "runtime", "extension"];

export interface AddWidgetDialogProps {
  open: boolean;
  existing: WidgetSpec[];
  onClose: () => void;
  /** Установка виджета: согласие пользователя на capabilities передаётся явно. */
  onAdd: (widget: WidgetSpec, approvedCapabilities: string[]) => void;
}

export function buildWidget(
  entry: WidgetCatalogEntry,
  existing: WidgetSpec[],
  refreshSeconds: number,
  approved: string[],
): WidgetSpec {
  return {
    id: widgetIdFor(entry.kind),
    kind: entry.kind,
    category: entry.category,
    title: entry.title,
    position: nextFreePosition(existing as GridItem[], entry.size),
    refresh_seconds: refreshSeconds,
    config: entry.extension !== undefined ? (entry.extension as unknown as Record<string, unknown>) : {},
    granted_capabilities: [...approved],
  };
}

/** Разрешения, на которые пользователь явно согласился в диалоге установки (§12.4). */
export function approvedPermissions(
  entry: WidgetCatalogEntry,
  consent: Record<string, boolean>,
): string[] {
  return (entry.extension?.manifest.requested_permissions ?? []).filter(
    (permission) => consent[`${entry.kind}:${permission}`] === true,
  );
}

export function AddWidgetDialog({ open, existing, onClose, onAdd }: AddWidgetDialogProps) {
  const [refresh, setRefresh] = useState("60");
  const [consent, setConsent] = useState<Record<string, boolean>>({});
  const [customTitle, setCustomTitle] = useState("Моё представление");
  const [customScript, setCustomScript] = useState(`{
  "tasks": count(tasks),
  "open": count(where(tasks, 'status', '!=', 'completed'))
}`);
  const [customError, setCustomError] = useState<string | null>(null);

  const installedKinds = useMemo(
    () => new Set(existing.map((widget) => widget.kind)),
    [existing],
  );

  const addEntry = (entry: WidgetCatalogEntry) => {
    const approved = approvedPermissions(entry, consent);
    onAdd(buildWidget(entry, existing, Number(refresh), approved), approved);
    onClose();
  };

  const addCustomView = () => {
    try {
      validateProgram(customScript);
    } catch (error) {
      setCustomError(error instanceof ExtensionScriptError ? error.message : String(error));
      return;
    }
    setCustomError(null);
    const id = widgetIdFor(`custom-${customTitle.toLowerCase().replace(/[^a-z0-9]+/g, "-") || "view"}`);
    const config: ExtensionWidgetConfig = {
      manifest: {
        id: `widgets.custom.${id.replace(/^widget\//, "")}`,
        version: "1.0.0",
        description: customTitle,
        requested_permissions: [],
        resource_limits: { max_memory_bytes: 65536, max_cpu_time_ms: 50 },
        enabled: true,
      },
      engine: "expr",
      script: customScript,
    };
    onAdd(
      {
        id,
        kind: "custom_view",
        category: "extension",
        title: customTitle || "Моё представление",
        position: nextFreePosition(existing as GridItem[], { w: 4, h: 2 }),
        refresh_seconds: Number(refresh),
        config: config as unknown as Record<string, unknown>,
        granted_capabilities: [],
      },
      [],
    );
    onClose();
  };

  return (
    <Modal open={open} title="Добавить виджет" onClose={onClose} size="lg">
      <div className="cockpit-add">
        <Select
          label="Интервал обновления"
          value={refresh}
          options={REFRESH_OPTIONS}
          onValueChange={setRefresh}
        />

        {CATEGORY_ORDER.map((category) => {
          const entries = WIDGET_CATALOG.filter((entry) => entry.category === category);
          if (entries.length === 0) return null;
          return (
            <section key={category} aria-label={CATEGORY_LABELS[category]}>
              <h3>{CATEGORY_LABELS[category]}</h3>
              <div className="cockpit-add-grid">
                {entries.map((entry) => {
                  const installed = installedKinds.has(entry.kind);
                  const permissions = entry.extension?.manifest.requested_permissions ?? [];
                  return (
                    <Card key={entry.kind} title={entry.title} subtitle={entry.description}>
                      {permissions.map((permission) => (
                        <Toggle
                          key={permission}
                          checked={consent[`${entry.kind}:${permission}`] === true}
                          onChange={(checked) =>
                            setConsent((prev) => ({ ...prev, [`${entry.kind}:${permission}`]: checked }))
                          }
                          label={`Разрешить ${permission}`}
                          hint="Возможность выдаётся только с вашего согласия"
                        />
                      ))}
                      <Button
                        variant="primary"
                        size="sm"
                        disabled={installed}
                        onClick={() => addEntry(entry)}
                      >
                        {installed ? "Уже установлен" : "Установить"}
                      </Button>
                    </Card>
                  );
                })}
              </div>
            </section>
          );
        })}

        <section aria-label="Своё представление">
          <h3>Своё представление</h3>
          <Card title="Выражения поверх данных" subtitle="config → computed state, без доступа к ОС">
            <Input
              label="Название"
              value={customTitle}
              onValueChange={setCustomTitle}
            />
            <Input
              label="Сценарий (карта выражений)"
              value={customScript}
              onValueChange={setCustomScript}
              hint={'Например: {"open": count(tasks)}'}
              error={customError ?? undefined}
            />
            <Button variant="primary" size="sm" onClick={addCustomView}>
              Создать представление
            </Button>
          </Card>
        </section>

        <div className="cockpit-add-note">
          <Badge tone="neutral">§12.4</Badge>
          Установка виджета происходит только по вашему явному согласию; расширение не может
          выдать себе полномочия само.
        </div>
      </div>
    </Modal>
  );
}
