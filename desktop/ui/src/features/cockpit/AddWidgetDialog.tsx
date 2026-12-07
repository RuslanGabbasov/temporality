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
import { t, useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";

const REFRESH_OPTIONS: Array<{ value: string; labelKey: MessageKey }> = [
  { value: "15", labelKey: "cockpit.refresh15" },
  { value: "30", labelKey: "cockpit.refresh30" },
  { value: "60", labelKey: "cockpit.refresh60" },
  { value: "300", labelKey: "cockpit.refresh300" },
  { value: "0", labelKey: "cockpit.refreshEvents" },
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
    title: t(entry.titleKey),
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
  useLocale();
  const [refresh, setRefresh] = useState("60");
  const [consent, setConsent] = useState<Record<string, boolean>>({});
  const [customTitle, setCustomTitle] = useState(t("cockpit.customViewDefault"));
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
        title: customTitle || t("cockpit.customViewDefault"),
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
    <Modal open={open} title={t("cockpit.addWidget")} onClose={onClose} size="lg">
      <div className="cockpit-add">
        <Select
          label={t("cockpit.refreshInterval")}
          value={refresh}
          options={REFRESH_OPTIONS.map((option) => ({ value: option.value, label: t(option.labelKey) }))}
          onValueChange={setRefresh}
        />

        {CATEGORY_ORDER.map((category) => {
          const entries = WIDGET_CATALOG.filter((entry) => entry.category === category);
          if (entries.length === 0) return null;
          return (
            <section key={category} aria-label={t(CATEGORY_LABELS[category])}>
              <h3>{t(CATEGORY_LABELS[category])}</h3>
              <div className="cockpit-add-grid">
                {entries.map((entry) => {
                  const installed = installedKinds.has(entry.kind);
                  const permissions = entry.extension?.manifest.requested_permissions ?? [];
                  return (
                    <Card key={entry.kind} title={t(entry.titleKey)} subtitle={t(entry.descriptionKey)}>
                      {permissions.map((permission) => (
                        <Toggle
                          key={permission}
                          checked={consent[`${entry.kind}:${permission}`] === true}
                          onChange={(checked) =>
                            setConsent((prev) => ({ ...prev, [`${entry.kind}:${permission}`]: checked }))
                          }
                          label={t("cockpit.allowPermission", { permission })}
                          hint={t("cockpit.consentOnly")}
                        />
                      ))}
                      <Button
                        variant="primary"
                        size="sm"
                        disabled={installed}
                        onClick={() => addEntry(entry)}
                      >
                        {installed ? t("cockpit.alreadyInstalled") : t("cockpit.install")}
                      </Button>
                    </Card>
                  );
                })}
              </div>
            </section>
          );
        })}

        <section aria-label={t("cockpit.customView")}>
          <h3>{t("cockpit.customView")}</h3>
          <Card title={t("cockpit.expressions")} subtitle={t("cockpit.expressionsSub")}>
            <Input
              label={t("common.title")}
              value={customTitle}
              onValueChange={setCustomTitle}
            />
            <Input
              label={t("cockpit.scriptField")}
              value={customScript}
              onValueChange={setCustomScript}
              hint={t("cockpit.scriptHint")}
              error={customError ?? undefined}
            />
            <Button variant="primary" size="sm" onClick={addCustomView}>
              {t("cockpit.createView")}
            </Button>
          </Card>
        </section>

        <div className="cockpit-add-note">
          <Badge tone="neutral">§12.4</Badge>
          {t("cockpit.consentNote")}
        </div>
      </div>
    </Modal>
  );
}
