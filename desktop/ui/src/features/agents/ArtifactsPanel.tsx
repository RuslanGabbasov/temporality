/**
 * Артефакты (§6.4): просмотр, сравнение версий построчно, комментарии,
 * согласование / отклонение / возврат на доработку, связи с задачами и workspace.
 */

import { lazy, Suspense, useMemo, useRef, useState } from "react";

import type { Artifact, ArtifactReviewCommand, UpdateArtifactCommand } from "../../api/types";
import { Badge, Button, Card, EmptyState, Select, Spinner, cx, formatTime } from "../../design";
import { diffLines, diffStats, type DiffRow } from "./artifactDiff";
import { downloadArtifact, versionContent } from "./api";
import { useFullArtifact } from "./ArtifactPreview";
import {
  AnnotationList,
  ArtifactBody,
  DocumentOutline,
  FragmentNotePopup,
  KIND_TITLES,
  REVIEW_TITLES,
  REVIEW_TONES,
  RichDiff,
  previewKind,
} from "../../shared";
import { useArtifactAnnotations } from "./useArtifactAnnotations";

// Тяжёлый бандл редактора (MDXEditor) грузится только при начале правки.
const ArtifactEditorLazy = lazy(() =>
  import("./ArtifactEditor").then((module) => ({ default: module.ArtifactEditor })),
);
import { useLocale } from "../../i18n";

function DiffView({ rows }: { rows: DiffRow[] }) {
  return (
    <div className="diff-view">
      {rows.map((row, index) => (
        <div key={index} className={cx("diff-row", `diff-row--${row.type}`)}>
          <span className="diff-row__num">{row.leftLine ?? ""}</span>
          <span className="diff-row__num">{row.rightLine ?? ""}</span>
          <span className="diff-row__mark">
            {row.type === "add" ? "+" : row.type === "del" ? "−" : " "}
          </span>
          <span className="diff-row__text">{row.text}</span>
        </div>
      ))}
    </div>
  );
}

interface Comment {
  author: string;
  text: string;
  created_at: string;
}

export interface ArtifactsPanelProps {
  artifacts: Artifact[];
  selectedId?: string;
  onSelect: (id: string) => void;
  onReview: (
    artifact: Artifact,
    action: ArtifactReviewCommand["action"],
    comment: string,
  ) => void;
  /** Правка тела: true — сохранено (approved открывает новую редакцию). */
  onEdit: (cmd: UpdateArtifactCommand) => Promise<boolean>;
}

export function ArtifactsPanel({ artifacts, selectedId, onSelect, onReview, onEdit }: ArtifactsPanelProps) {
  const { t } = useLocale();
  const [leftVersion, setLeftVersion] = useState<string>("");
  const [rightVersion, setRightVersion] = useState<string>("");
  const [compare, setCompare] = useState(false);
  const [reviewComment, setReviewComment] = useState("");
  const [comment, setComment] = useState("");
  const [comments, setComments] = useState<Record<string, Comment[]>>({});
  const [editing, setEditing] = useState(false);
  const [draftText, setDraftText] = useState("");
  const [editBaseline, setEditBaseline] = useState("");
  const [cancelArmed, setCancelArmed] = useState(false);
  const [editError, setEditError] = useState<string | undefined>();
  const [saveNotice, setSaveNotice] = useState<string | null>(null);
  // Боковые панели просмотрщика сворачиваются (§3.2): список артефактов и
  // рейл «Содержание/Замечания» не должны сжимать документ в узкую колонку.
  const [listOpen, setListOpen] = useState(true);
  const [railOpen, setRailOpen] = useState(true);
  // Тело документа — корень для outline (§6.3): заголовкам проставляются
  // якоря, переходы и подсветка раздела синхронизируются с прокруткой.
  const bodyRef = useRef<HTMLDivElement | null>(null);

  const artifact = artifacts.find((a) => a.id === selectedId) ?? artifacts[0];
  const { artifact: loaded, loading: contentLoading } = useFullArtifact(artifact);
  const view = loaded ?? artifact;
  const versions = view?.versions ?? [];
  const versionOptions = versions.map((v) => ({
    value: v.id,
    label: `v${v.version}${v.status === "draft" ? ` (${t("agents.versionDraft")})` : ""} — ${formatTime(new Date(v.created_at))}`,
  }));
  const left = leftVersion || versions[versions.length - 2]?.id || "";
  const right = rightVersion || view?.current_version || "";

  const rows = useMemo(() => {
    if (!view || !compare) return [];
    return diffLines(versionContent(view, left), versionContent(view, right));
  }, [view, compare, left, right]);
  const stats = diffStats(rows);
  const bodyText = view ? versionContent(view, right) : "";
  const bodyVersion = versions.find((v) => v.id === right)?.version;
  const viewKind = view ? previewKind(view.mime_type, view.title).kind : "text";
  const editable = viewKind === "markdown" || viewKind === "text";
  // Правка не должна теряться молча (§6.5): грязный черновик требует
  // подтверждённой отмены.
  const dirty = editing && draftText !== editBaseline;
  // Замечания к фрагментам (§6.4): выделение → попап, метки в документе,
  // список с навигацией; активны только в режиме просмотра тела.
  const notes = useArtifactAnnotations({
    artifactId: view?.id,
    version: bodyVersion,
    content: bodyText,
    bodyRef,
    enabled: !editing && !compare && bodyText !== "",
  });

  const saveEdit = async () => {
    if (!view) return;
    const ok = await onEdit({ artifact_id: view.id, content: draftText });
    if (ok) {
      setEditing(false);
      setCancelArmed(false);
    } else {
      setEditError(t("agents.editFailed"));
    }
  };

  // Возврат к предыдущей версии (§6.5): её содержимое становится новой
  // редакцией — история не переписывается.
  const revertToVersion = async (versionId: string) => {
    if (!view) return;
    const ok = await onEdit({ artifact_id: view.id, content: versionContent(view, versionId) });
    setSaveNotice(ok ? t("agents.revertDone") : t("agents.revertFailed"));
    globalThis.setTimeout?.(() => setSaveNotice(null), 2500);
    if (ok) setCompare(false);
  };

  if (!artifact) {
    return <EmptyState title={t("agents.noArtifacts")} description={t("agents.noArtifactsDesc")} />;
  }

  const artifactComments = comments[artifact.id] ?? [];

  return (
    <div className={cx("artifacts-panel", !listOpen && "artifacts-panel--solo")}>
      {listOpen && (
        <aside className="artifact-list">
        <div className="thread-list__header">{t("agents.artifacts")}</div>
        {artifacts.map((item) => (
          <button
            key={item.id}
            type="button"
            className={cx("thread-item", item.id === artifact.id && "thread-item--active")}
            onClick={() => {
              onSelect(item.id);
              setCompare(false);
              setLeftVersion("");
              setRightVersion("");
            }}
          >
            <span className="thread-item__title">{item.title}</span>
            <span className="thread-item__meta">
              <Badge tone="neutral">{t(KIND_TITLES[item.kind])}</Badge>
              <Badge tone={REVIEW_TONES[item.review_state]}>{t(REVIEW_TITLES[item.review_state])}</Badge>
            </span>
          </button>
        ))}
      </aside>
      )}

      <section className="artifact-viewer">
        <header className="artifact-viewer__header">
          <div>
            <h2>{artifact.title}</h2>
            <div className="dialog-pane__meta">
              <Badge tone="neutral">{t(KIND_TITLES[artifact.kind])}</Badge>
              <Badge tone={REVIEW_TONES[artifact.review_state]}>{t(REVIEW_TITLES[artifact.review_state])}</Badge>
              {artifact.mime_type && <Badge tone="info">{artifact.mime_type}</Badge>}
              {artifact.size_bytes !== undefined && (
                <Badge tone="neutral">{t("agents.sizeKb", { size: Math.round(artifact.size_bytes / 1024) })}</Badge>
              )}
              <Badge tone="neutral">{t("agents.createdBy", { name: artifact.created_by ?? "—" })}</Badge>
            </div>
          </div>
          {/* Тумблеры боковых панелей: документу нужна ширина (§3.2). */}
          <div className="chip-row">
            <Button
              size="sm"
              variant="ghost"
              aria-pressed={listOpen}
              onClick={() => setListOpen((open) => !open)}
            >
              {t("agents.artifacts")}
            </Button>
            <Button
              size="sm"
              variant="ghost"
              aria-pressed={railOpen}
              onClick={() => setRailOpen((open) => !open)}
            >
              {t("agents.outlineTitle")}
            </Button>
          </div>
        </header>

        <div className="chip-row">
          {artifact.agent_task_id && <span className="chip">{t("agents.artifactAgentTask", { id: artifact.agent_task_id })}</span>}
          {artifact.task_id && <span className="chip">{t("agents.taskLabel", { id: artifact.task_id })}</span>}
          {artifact.workspace_id && <span className="chip">{t("agents.workspaceLabel", { id: artifact.workspace_id })}</span>}
        </div>

        <Card
          title={t("agents.versions")}
          actions={
            <div className="chip-row">
              <Button
                size="sm"
                variant="secondary"
                disabled={bodyText === ""}
                onClick={() => {
                  if (!view) return;
                  void downloadArtifact(view, bodyText)
                    .then((path) => {
                      setSaveNotice(path !== "" ? t("agents.savedShort") : t("agents.downloadFailed"));
                    })
                    .catch((error: unknown) => {
                      setSaveNotice(
                        `${t("agents.downloadFailed")}: ${error instanceof Error ? error.message : String(error)}`,
                      );
                    })
                    .finally(() => {
                      globalThis.setTimeout?.(() => setSaveNotice(null), 4000);
                    });
                }}
              >
                {saveNotice ?? t("agents.download")}
              </Button>
              <Button
                size="sm"
                variant="secondary"
                disabled={!editable}
                onClick={() => {
                  const initial = view ? (view.content ?? versionContent(view, view.current_version)) : "";
                  setDraftText(initial);
                  setEditBaseline(initial);
                  setCancelArmed(false);
                  setEditError(undefined);
                  setEditing(true);
                }}
              >
                {t("agents.editArtifact")}
              </Button>
              <Button
                size="sm"
                variant="secondary"
                disabled={versions.length < 2 && !compare}
                onClick={() => setCompare(!compare)}
              >
                {compare ? t("agents.hideCompare") : t("agents.compareVersions")}
              </Button>
            </div>
          }
        >
          {/* Контролы версий — часть сравнения (§6.6): вне режима diff
              выбор «левой/правой» бессмысленен. */}
          {compare && (
            <div className="version-controls">
              <Select
                label={t("agents.leftVersion")}
                value={left}
                options={versionOptions}
                onValueChange={setLeftVersion}
              />
              <Select
                label={t("agents.rightVersion")}
                value={right}
                options={versionOptions}
                onValueChange={setRightVersion}
              />
            </div>
          )}
          {editing ? (
            <div className="artifact-editor-pane">
              <Suspense fallback={<Spinner label={t("agents.loading")} />}>
                <ArtifactEditorLazy key={view?.id ?? "editor"} markdown={draftText} onChange={setDraftText} />
              </Suspense>
              {dirty && <p className="muted">{t("agents.editDirty")}</p>}
              {editError !== undefined && <div className="error-banner">{editError}</div>}
              <div className="chip-row">
                <Button size="sm" variant="primary" disabled={draftText.trim() === "" || !dirty} onClick={() => void saveEdit()}>
                  {t("common.save")}
                </Button>
                <Button
                  size="sm"
                  variant="secondary"
                  onClick={() => {
                    // Грязный черновик отменяется только подтверждённо (§6.5).
                    if (dirty && !cancelArmed) {
                      setCancelArmed(true);
                      return;
                    }
                    setCancelArmed(false);
                    setEditing(false);
                  }}
                >
                  {cancelArmed ? t("agents.editCancelConfirm") : t("common.cancel")}
                </Button>
              </div>
            </div>
          ) : compare ? (
            <>
              <div className="chip-row">
                <Button size="sm" variant="secondary" onClick={() => void revertToVersion(left)}>
                  {t("agents.revertVersion")}
                </Button>
              </div>
              <RichDiff
                oldText={versionContent(view, left)}
                newText={bodyText}
                oldLabel={`v${versions.find((v) => v.id === left)?.version ?? "?"}`}
                newLabel={`v${versions.find((v) => v.id === right)?.version ?? "?"}`}
                format={viewKind === "markdown" ? "markdown" : "text"}
              />
              <details className="rich-diff__raw">
                <summary>{t("agents.lineDiff")}</summary>
                <p className="muted">
                  {t("agents.diffStats", { added: stats.added, removed: stats.removed, unchanged: stats.unchanged })}
                </p>
                {rows.length === 0 ? (
                  <EmptyState compact title={t("agents.versionsIdentical")} />
                ) : (
                  <DiffView rows={rows} />
                )}
              </details>
            </>
          ) : contentLoading ? (
            <Spinner label={t("agents.loading")} />
          ) : bodyText !== "" ? (
            <>
              <div className="artifact-viewer__body">
                {railOpen && (
                  <aside className="artifact-viewer__rail">
                    <DocumentOutline content={bodyText} rootRef={bodyRef} />
                    <AnnotationList
                      items={notes.items}
                      activeId={notes.activeId}
                      onActivate={notes.focus}
                      onDelete={(id) => void notes.remove(id)}
                    />
                    {notes.error !== undefined && <p className="danger-text">{notes.error}</p>}
                  </aside>
                )}
                <div ref={bodyRef} className="artifact-viewer__doc">
                  <ArtifactBody artifact={view} content={bodyText} onArtifactRef={onSelect} />
                </div>
              </div>
              {notes.menu !== null && (
                <FragmentNotePopup
                  menu={notes.menu}
                  draft={notes.draft}
                  setDraft={notes.setDraft}
                  busy={notes.busy}
                  onSave={() => void notes.saveDraft()}
                  onCancel={notes.close}
                />
              )}
            </>
          ) : (
            <EmptyState compact title={t("agents.previewEmpty")} />
          )}
        </Card>

        <Card title={t("agents.review")} subtitle={t("agents.reviewSub")}>
          <textarea
            className="composer__input"
            placeholder={t("agents.reviewCommentPlaceholder")}
            value={reviewComment}
            onChange={(e) => setReviewComment(e.target.value)}
          />
          <div className="chip-row">
            <Button
              variant="primary"
              onClick={() => {
                onReview(artifact, "approve", reviewComment);
                setReviewComment("");
              }}
            >
              {t("agents.approve")}
            </Button>
            <Button
              variant="danger"
              onClick={() => {
                onReview(artifact, "reject", reviewComment);
                setReviewComment("");
              }}
            >
              {t("agents.reject")}
            </Button>
            <Button
              variant="secondary"
              onClick={() => {
                onReview(artifact, "request_changes", reviewComment);
                setReviewComment("");
              }}
            >
              {t("agents.requestChanges")}
            </Button>
          </div>
          <p className="muted">
            {t("agents.currentVersion", { current: versions.find((v) => v.id === artifact.current_version)?.version ?? "?", total: versions.length })}
          </p>
        </Card>

        <Card title={t("agents.commentsCount", { count: artifactComments.length })}>
          <ul className="comment-list">
            {artifactComments.map((item, index) => (
              <li key={index}>
                <strong>{item.author}</strong>
                <span className="muted"> {formatTime(new Date(item.created_at))}</span>
                <div>{item.text}</div>
              </li>
            ))}
          </ul>
          <textarea
            className="composer__input"
            placeholder={t("agents.addCommentPlaceholder")}
            value={comment}
            onChange={(e) => setComment(e.target.value)}
          />
          <Button
            variant="secondary"
            disabled={!comment.trim()}
            onClick={() => {
              setComments((prev) => ({
                ...prev,
                [artifact.id]: [
                  ...(prev[artifact.id] ?? []),
                  { author: t("agents.you"), text: comment.trim(), created_at: new Date().toISOString() },
                ],
              }));
              setComment("");
            }}
          >
            {t("agents.addComment")}
          </Button>
        </Card>
      </section>
    </div>
  );
}
