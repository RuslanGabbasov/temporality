/**
 * Артефакт на согласование в очереди внимания (§5.3, §8.3 ТЗ next-ux-refactoring2).
 *
 * «Из любого элемента очереди должно быть возможно вернуться непосредственно к
 * месту возникновения события». Раньше артефакт был строкой без действия:
 * посмотреть его содержимое и решить было негде — отдельного раздела
 * «Артефакты» в рабочем месте больше нет, и это правильно, но решение должно
 * приниматься там, где о нём спросили.
 */

import { useEffect, useState } from "react";

import type { Artifact } from "../../api/types";
import { Badge, Button, Markdown } from "../../design";
import { useLocale } from "../../i18n";
import { loadArtifact } from "../agent/api";
import { useArtifactProject } from "./useArtifactProject";
import { openReviewWindow } from "./api";
import type { WaitingItem } from "./aggregate";

export interface ArtifactReviewCardProps {
  item: WaitingItem;
}

/** Содержимое артефакта и его версии: человек согласует то, что видит. */
export function ArtifactReviewCard({ item }: ArtifactReviewCardProps) {
  const { t } = useLocale();
  const [artifact, setArtifact] = useState<Artifact | null>(null);
  const [versionId, setVersionId] = useState<string | undefined>();
  const [error, setError] = useState<string | undefined>();
  // Картинки /workspace/… в теле читаются из хранилища проекта задачи.
  // Хук — до ранних выходов: правила хуков не допускают условных вызовов.
  const project = useArtifactProject(artifact);

  const artifactId = item.link?.artifact_id;

  useEffect(() => {
    if (artifactId === undefined) return;
    let cancelled = false;
    void loadArtifact(artifactId)
      .then((loaded) => {
        if (cancelled) return;
        setArtifact(loaded);
        setVersionId(loaded?.current_version);
      })
      .catch((err: unknown) => {
        if (!cancelled) setError(err instanceof Error ? err.message : String(err));
      });
    return () => {
      cancelled = true;
    };
  }, [artifactId]);

  if (artifactId === undefined) return null;
  if (error !== undefined) return <p className="muted">{t("attention.artifactError", { error })}</p>;
  if (artifact === null) return <p className="muted">{t("attention.artifactLoading")}</p>;

  const versions = artifact.versions ?? [];
  const shown = versions.find((version) => version.id === versionId) ?? versions[versions.length - 1];
  const content = shown?.summary ?? artifact.content ?? artifact.description ?? "";

  return (
    <div className="attention__artifact">
      <div className="attention__artifact-head">
        {/* Название уже сказано строкой очереди — здесь только то, чего там
            нет: вид результата и кто его подготовил (§12.3 не дублировать). */}
        <Badge tone="neutral">{t(`artifactKind.${artifact.kind}` as never)}</Badge>
        {artifact.created_by !== undefined && (
          <span className="muted">{t("attention.artifactBy", { name: artifact.created_by })}</span>
        )}
        {/* Многооконность: согласовать большой документ удобнее в отдельном
            окне — без навигации очереди, с тулбаром решения и примечаниями. */}
        <Button
          size="sm"
          variant="secondary"
          className="attention__artifact-open"
          onClick={() => void openReviewWindow(artifact.id, artifact.title)}
        >
          {t("review.openInWindow")}
        </Button>
      </div>

      {versions.length > 1 && (
        <div className="attention__versions" role="tablist" aria-label={t("attention.versions")}>
          {versions.map((version, index) => (
            <button
              key={version.id}
              type="button"
              role="tab"
              aria-selected={version.id === (shown?.id ?? versionId)}
              className="attention__version"
              onClick={() => setVersionId(version.id)}
            >
              {t("attention.version", { number: version.version ?? index + 1 })}
            </button>
          ))}
        </div>
      )}

      <div className="attention__artifact-body">
        {content.trim() === "" ? (
          <p className="muted">{t("attention.artifactEmpty")}</p>
        ) : (
          <Markdown content={content} project={project} />
        )}
      </div>
    </div>
  );
}
