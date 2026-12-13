/**
 * Артефакты (§6.4): просмотр, сравнение версий построчно, комментарии,
 * согласование / отклонение / возврат на доработку, связи с задачами и workspace.
 */

import { lazy, Suspense, useEffect, useMemo, useState } from "react";

import type { Artifact, ArtifactReviewCommand, UpdateArtifactCommand } from "../../api/types";
import { Badge, Button, Card, EmptyState, Select, Spinner, cx, formatTime } from "../../design";
import { diffLines, diffStats, type DiffRow } from "./artifactDiff";
import { downloadArtifact, displayedVersion, versionContent } from "./api";
import { useFullArtifact } from "./ArtifactPreview";
import {
  KIND_TITLES,
  REVIEW_TITLES,
  REVIEW_TONES,
  RichDiff,
  previewKind,
  ChevronIcon,
  ConfirmDialog,
} from "../../shared";
import { TrashIcon } from "./icons";
import { ArtifactDocument } from "./ArtifactDocument";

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
  /** Удаление артефакта со всеми версиями (§11): true — удалён. */
  onDelete?: (id: string) => Promise<boolean>;
}

export function ArtifactsPanel({ artifacts, selectedId, onSelect, onReview, onEdit, onDelete }: ArtifactsPanelProps) {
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
  const [deleteOpen, setDeleteOpen] = useState(false);
  const [listOpen, setListOpen] = useState(true);
  // Поиск по списку — как в вебе: черновик ввода + дебаунс 300 мс.
  const [searchDraft, setSearchDraft] = useState("");
  const [searchQuery, setSearchQuery] = useState("");

  useEffect(() => {
    const timer = setTimeout(() => setSearchQuery(searchDraft), 300);
    return () => clearTimeout(timer);
  }, [searchDraft]);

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
  // Замечания привязаны к номеру версии; фолбэк на current_version не даёт
  // пустому списку строк версий (старый сервер) молча отключить меню выделения.
  const bodyVersion = view ? displayedVersion(view, right) : undefined;
  const viewKind = view ? previewKind(view.mime_type, view.title).kind : "text";
  const editable = viewKind === "markdown" || viewKind === "text";
  // Правка не должна теряться молча (§6.5): грязный черновик требует
  // подтверждённой отмены.
  const dirty = editing && draftText !== editBaseline;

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

  // Поля поиска — как в вебе (title/id/description); фильтр на клиенте:
  // список приходит из локального снимка состояния, а не с сервера.
  const needle = searchQuery.trim().toLowerCase();
  const visibleArtifacts =
    needle === ""
      ? artifacts
      : artifacts.filter(
          (item) =>
            item.title.toLowerCase().includes(needle) ||
            item.id.toLowerCase().includes(needle) ||
            (item.description ?? "").toLowerCase().includes(needle),
        );

  return (
    <div className={cx("artifacts-panel", !listOpen && "artifacts-panel--list-collapsed")}>
      {/* Список смонтирован всегда: сворачивание — кнопкой-заголовком внутри
          блока (эталон — шеврон «Содержания», §3.2), свёрнутый список
          сжимается до шеврона, отдавая ширину документу. */}
      <aside className={cx("artifact-list", !listOpen && "artifact-list--collapsed")}>
        <button
          type="button"
          className="artifact-list__toggle"
          aria-pressed={listOpen}
          title={listOpen ? t("agents.hideArtifactList") : t("agents.showArtifactList")}
          onClick={() => setListOpen((open) => !open)}
        >
          {listOpen && <span className="artifact-list__title">{t("agents.artifacts")}</span>}
          <ChevronIcon
            size={12}
            style={{ transform: listOpen ? "rotate(180deg)" : "none", transition: "transform 120ms" }}
          />
        </button>
        {listOpen && (
          <>
            {/* Поиск — в шапке списка (как в вебе): ввод, очистка,
                пустое состояние. */}
            <div className="artifact-list__search">
              <input
                type="text"
                value={searchDraft}
                onChange={(e) => setSearchDraft(e.target.value)}
                placeholder={t("agents.artifactsSearchPlaceholder")}
                aria-label={t("agents.artifactsSearchPlaceholder")}
              />
              {searchDraft !== "" && (
                <button
                  type="button"
                  className="artifact-list__clear"
                  title={t("agents.artifactsSearchClear")}
                  aria-label={t("agents.artifactsSearchClear")}
                  onClick={() => {
                    setSearchDraft("");
                    setSearchQuery("");
                  }}
                >
                  ✕
                </button>
              )}
            </div>
            {visibleArtifacts.length === 0 ? (
              <p className="artifact-list__empty">{t("agents.artifactsSearchEmpty")}</p>
            ) : (
              visibleArtifacts.map((item) => (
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
              ))
            )}
          </>
        )}
      </aside>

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
          {/* Шапка без кнопок управления: список сворачивается в своём
              блоке, содержание — в статье (§3.2). */}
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
              {onDelete !== undefined && (
                <Button
                  size="sm"
                  variant="ghost"
                  icon={<TrashIcon />}
                  title={t("agents.deleteArtifact")}
                  aria-label={t("agents.deleteArtifact")}
                  onClick={() => setDeleteOpen(true)}
                />
              )}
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
            <ArtifactDocument
              artifact={view}
              content={bodyText}
              version={bodyVersion}
              enabled={!editing && !compare}
              onArtifactRef={onSelect}
            />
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
      <ConfirmDialog
        open={deleteOpen}
        title={t("agents.deleteArtifact")}
        description={t("agents.deleteArtifactConfirm")}
        onConfirm={() => {
          if (onDelete === undefined || view === null) return;
          void onDelete(view.id).then((ok) => {
            if (!ok) setSaveNotice(t("agents.deleteFailed"));
          });
        }}
        onClose={() => setDeleteOpen(false)}
      />
    </div>
  );
}
