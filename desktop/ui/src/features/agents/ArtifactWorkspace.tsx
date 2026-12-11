/**
 * Рабочая поверхность артефакта (§11): полноценный просмотрщик поверх
 * диалога — версии, сравнение, замечания, редактирование и согласование —
 * с возвратом в диалог на прежнее место. Вместо маленькой модалки.
 */

import { useState } from "react";

import type { Artifact, ArtifactReviewCommand, UpdateArtifactCommand } from "../../api/types";
import { Button } from "../../design";
import { useLocale } from "../../i18n";
import { ArtifactsPanel } from "./ArtifactsPanel";

export interface ArtifactWorkspaceProps {
  artifacts: Artifact[];
  /** Артефакт, с которого открыли поверхность (чип сообщения, панель). */
  artifactId: string;
  onReview: (artifact: Artifact, action: ArtifactReviewCommand["action"], comment: string) => void;
  onEdit: (cmd: UpdateArtifactCommand) => Promise<boolean>;
  onDelete: (id: string) => Promise<boolean>;
  onBack: () => void;
}

export function ArtifactWorkspace({
  artifacts,
  artifactId,
  onReview,
  onEdit,
  onDelete,
  onBack,
}: ArtifactWorkspaceProps) {
  const { t } = useLocale();
  const [selectedId, setSelectedId] = useState(artifactId);

  return (
    <div className="artifact-workspace" role="dialog" aria-label={t("agents.artifactWorkspace")}>
      <div className="artifact-workspace__bar">
        <Button variant="ghost" onClick={onBack}>
          {t("agents.backToDialog")}
        </Button>
      </div>
      <ArtifactsPanel
        artifacts={artifacts}
        selectedId={selectedId}
        onSelect={setSelectedId}
        onReview={onReview}
        onEdit={onEdit}
        onDelete={onDelete}
      />
    </div>
  );
}
