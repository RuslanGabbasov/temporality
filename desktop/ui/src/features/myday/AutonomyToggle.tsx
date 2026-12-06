/**
 * Переключатель уровня автономии Supervisor (§14.4): Advisory / Assisted /
 * Scoped Autonomy с ограничениями. Инвариант «никаких авто-отмен встреч и
 * изменения чужих обязательств» действует на всех уровнях.
 */

import { Badge, Select } from "../../design";
import type { AutonomyLevel } from "./autonomy";
import { AUTONOMY_HINTS, AUTONOMY_LABELS, AUTONOMY_LEVELS } from "./autonomy";

export interface AutonomyToggleProps {
  value: AutonomyLevel;
  onChange: (level: AutonomyLevel) => void;
}

export function AutonomyToggle({ value, onChange }: AutonomyToggleProps) {
  return (
    <div className="autonomy-toggle">
      <Select
        label={
          <>
            Supervisor autonomy <Badge tone="info">{AUTONOMY_LABELS[value]}</Badge>
          </>
        }
        value={value}
        options={AUTONOMY_LEVELS.map((level) => ({ value: level, label: AUTONOMY_LABELS[level] }))}
        onValueChange={(next) => onChange(next as AutonomyLevel)}
        hint={AUTONOMY_HINTS[value]}
      />
    </div>
  );
}
