/**
 * Раздел «Артефакты» (§6): собственная навигационная секция — изучение
 * версий, сравнение, комментарии и согласование результатов агентов.
 * Тело — ArtifactsPanel (перенесён из вкладки Agent Workspace).
 */

import { useCallback, useEffect, useState } from "react";

import type { Artifact, ArtifactReviewCommand, UpdateArtifactCommand } from "../../api/types";
import { Spinner, EmptyState } from "../../design";
import { useLocale } from "../../i18n";
import { ArtifactsPanel } from "../agents/ArtifactsPanel";
import { applyReview, deleteArtifact, loadArtifacts, reviewArtifact, updateArtifact } from "../agents/api";
import { consumeArtifactJump, onArtifactJump } from "./navigation";
import "../agents/agents.css";

export function ArtifactsScreen() {
  const { t } = useLocale();
  const [artifacts, setArtifacts] = useState<Artifact[]>([]);
  const [selectedId, setSelectedId] = useState<string | undefined>();
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | undefined>();

  useEffect(() => {
    let cancelled = false;
    loadArtifacts()
      .then((loaded) => {
        if (cancelled) return;
        setArtifacts(loaded);
        setLoading(false);
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        setError(err instanceof Error ? err.message : String(err));
        setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  const handleReview = useCallback(
    (artifact: Artifact, action: ArtifactReviewCommand["action"], comment: string) => {
      void reviewArtifact({
        artifact_id: artifact.id,
        version_id: artifact.current_version,
        action,
        comment: comment.trim() || undefined,
      }).then((updated) => {
        const next = updated ?? applyReview(artifact, action);
        setArtifacts((prev) => prev.map((item) => (item.id === next.id ? next : item)));
      });
    },
    [],
  );

  // Правка артефакта: черновик на месте, approved → новая редакция (draft v+1).
  const handleEdit = useCallback(async (cmd: UpdateArtifactCommand): Promise<boolean> => {
    const updated = await updateArtifact(cmd);
    if (updated === null) return false;
    setArtifacts((prev) => prev.map((item) => (item.id === updated.id ? updated : item)));
    return true;
  }, []);

  // Удаление артефакта (§11): убираем из списка и выбора.
  const handleDelete = useCallback(async (id: string): Promise<boolean> => {
    const ok = await deleteArtifact(id);
    if (ok) {
      setArtifacts((prev) => prev.filter((item) => item.id !== id));
      setSelectedId((prev) => (prev === id ? undefined : prev));
    }
    return ok;
  }, []);

  // Переход «к артефакту» из Waiting for Me (§6.5): выбираем артефакт в
  // списке. Пока раздел не открыт, событие откладывается — забираем
  // отложенное при монтировании, иначе выбор терялся (панель показывала
  // первый попавшийся артефакт).
  useEffect(() => onArtifactJump((next) => {
    consumeArtifactJump(); // доставлено живьём — не оставляем отложенную копию
    setSelectedId(next.artifactId);
  }), []);

  useEffect(() => {
    const pending = consumeArtifactJump();
    if (!pending) return;
    setSelectedId(pending.artifactId);
  }, []);

  // artifacts-screen — список артефактов тянется во всю высоту окна (как в
  // вебе); без него панель остаётся контейнерной (модалки и превью).
  return (
    <div className="screen agents-screen artifacts-screen">
      <h1>{t("nav.artifacts")}</h1>
      {error && <div className="error-banner">{t("common.loadError", { error })}</div>}
      {loading ? (
        <Spinner label={t("agents.loading")} />
      ) : artifacts.length === 0 ? (
        <EmptyState title={t("agents.noArtifacts")} description={t("agents.noArtifactsDesc")} />
      ) : (
        <ArtifactsPanel
          artifacts={artifacts}
          selectedId={selectedId}
          onSelect={setSelectedId}
          onReview={handleReview}
          onEdit={handleEdit}
          onDelete={handleDelete}
        />
      )}
    </div>
  );
}
