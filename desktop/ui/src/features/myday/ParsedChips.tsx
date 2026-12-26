/** Чипы предпросмотра распознанного быстрого ввода (срок, проект, приоритет, оценка). */

import type { Project } from "../../api/types";
import type { BadgeTone } from "../../design";
import { Badge, Tooltip } from "../../design";
import { formatDue, formatMinutes } from "../../design/format";
import { useLocale } from "../../i18n";
import type { ParsedQuickTask } from "./quickInput";

export interface ParsedChipsProps {
  parsed: ParsedQuickTask;
  projects: Project[];
}

export function ParsedChips({ parsed, projects }: ParsedChipsProps) {
  const { t } = useLocale();
  const project = parsed.projectTag
    ? projects.find((p) => p.name.toLowerCase() === parsed.projectTag)
    : undefined;

  const chips: Array<{ key: string; label: string; tooltip: string; tone: BadgeTone }> = [];
  if (parsed.dueAt !== undefined) {
    chips.push({ key: "due", label: formatDue(parsed.dueAt), tooltip: t("quick.chipDeadline"), tone: "accent" });
  }
  if (project) {
    chips.push({ key: "project", label: `#${project.name}`, tooltip: t("quick.chipProject"), tone: "info" });
  } else if (parsed.projectTag !== undefined) {
    chips.push({
      key: "project",
      label: `#${parsed.projectTag}?`,
      tooltip: t("chips.unknownProjectNotLinked"),
      tone: "warning",
    });
  }
  if (parsed.priority !== undefined) {
    chips.push({ key: "priority", label: parsed.priority, tooltip: t("quick.chipPriority"), tone: "neutral" });
  }
  if (parsed.estimateMinutes !== undefined) {
    chips.push({
      key: "estimate",
      label: formatMinutes(parsed.estimateMinutes),
      tooltip: t("quick.chipEstimate"),
      tone: "neutral",
    });
  }
  if (parsed.folder !== undefined) {
    chips.push({
      key: "folder",
      label: `@folder:${parsed.folder}`,
      tooltip: t("quick.chipFolder"),
      tone: "info",
    });
  }
  for (const mention of parsed.mentions) {
    chips.push({ key: `mention-${mention}`, label: `@${mention}`, tooltip: t("chips.mention"), tone: "neutral" });
  }

  if (chips.length === 0) return null;
  return (
    <div className="parsed-chips">
      {chips.map((chip) => (
        <Tooltip key={chip.key} label={chip.tooltip} placement="bottom">
          <Badge tone={chip.tone}>{chip.label}</Badge>
        </Tooltip>
      ))}
    </div>
  );
}
