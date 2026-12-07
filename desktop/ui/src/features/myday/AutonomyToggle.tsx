/**
 * Переключатель уровня автономии Supervisor (§14.4): Advisory / Assisted /
 * Scoped Autonomy с ограничениями. Инвариант «никаких авто-отмен встреч и
 * изменения чужих обязательств» действует на всех уровнях.
 */

import { Badge, Select } from "../../design";
import type { AutonomyLevel } from "./autonomy";
import { AUTONOMY_HINTS, AUTONOMY_LABELS, AUTONOMY_LEVELS } from "./autonomy";
import { useLocale } from "../../i18n";

export interface AutonomyToggleProps {
  value: AutonomyLevel;
  onChange: (level: AutonomyLevel) => void;
}

export function AutonomyToggle({ value, onChange }: AutonomyToggleProps) {
  const { t } = useLocale();
  return (
    <div className="autonomy-toggle">
      <Select
        label={
          <>
            {t("autonomy.toggleLabel")} <Badge tone="info">{t(AUTONOMY_LABELS[value])}</Badge>
          </>
        }
        value={value}
        options={AUTONOMY_LEVELS.map((level) => ({ value: level, label: t(AUTONOMY_LABELS[level]) }))}
        onValueChange={(next) => onChange(next as AutonomyLevel)}
        hint={t(AUTONOMY_HINTS[value])}
      />
    </div>
  );
}
