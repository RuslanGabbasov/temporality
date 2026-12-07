/**
 * Артефакты (§6.4): просмотр, сравнение версий построчно, комментарии,
 * согласование / отклонение / возврат на доработку, связи с задачами и workspace.
 */

import { useMemo, useState } from "react";

import type { Artifact, ArtifactKind, ArtifactReviewCommand, ArtifactReviewState } from "../../api/types";
import { Badge, Button, Card, EmptyState, Select, cx, formatTime } from "../../design";
import { diffLines, diffStats, type DiffRow } from "./artifactDiff";
import { versionContent } from "./api";
import { useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";

const KIND_TITLES: Record<ArtifactKind, MessageKey> = {
  document: "agents.kind.document",
  report: "agents.kind.report",
  code: "agents.kind.code",
  image: "agents.kind.image",
  table: "agents.kind.table",
  structured_data: "agents.kind.structured_data",
  plan: "agents.kind.plan",
  check_result: "agents.kind.check_result",
  evidence_package: "agents.kind.evidence_package",
};

const REVIEW_TITLES: Record<ArtifactReviewState, MessageKey> = {
  pending: "agents.reviewState.pending",
  approved: "agents.reviewState.approved",
  rejected: "agents.reviewState.rejected",
  changes_requested: "agents.reviewState.changes_requested",
};

const REVIEW_TONES: Record<ArtifactReviewState, "warning" | "success" | "danger" | "info"> = {
  pending: "warning",
  approved: "success",
  rejected: "danger",
  changes_requested: "info",
};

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
}

export function ArtifactsPanel({ artifacts, selectedId, onSelect, onReview }: ArtifactsPanelProps) {
  const { t } = useLocale();
  const [leftVersion, setLeftVersion] = useState<string>("");
  const [rightVersion, setRightVersion] = useState<string>("");
  const [compare, setCompare] = useState(false);
  const [reviewComment, setReviewComment] = useState("");
  const [comment, setComment] = useState("");
  const [comments, setComments] = useState<Record<string, Comment[]>>({});

  const artifact = artifacts.find((a) => a.id === selectedId) ?? artifacts[0];
  const versionOptions = (artifact?.versions ?? []).map((v) => ({
    value: v.id,
    label: `v${v.version} — ${formatTime(new Date(v.created_at))}`,
  }));
  const left = leftVersion || artifact?.versions[artifact.versions.length - 2]?.id || "";
  const right = rightVersion || artifact?.current_version || "";

  const rows = useMemo(() => {
    if (!artifact || !compare) return [];
    return diffLines(versionContent(artifact, left), versionContent(artifact, right));
  }, [artifact, compare, left, right]);
  const stats = diffStats(rows);

  if (!artifact) {
    return <EmptyState title={t("agents.noArtifacts")} description={t("agents.noArtifactsDesc")} />;
  }

  const artifactComments = comments[artifact.id] ?? [];

  return (
    <div className="artifacts-panel">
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
              <Button size="sm" variant="secondary" onClick={() => setCompare(!compare)}>
                {compare ? t("agents.hideCompare") : t("agents.compareVersions")}
              </Button>
            </div>
          }
        >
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
          {compare ? (
            <>
              <p className="muted">
                {t("agents.diffStats", { added: stats.added, removed: stats.removed, unchanged: stats.unchanged })}
              </p>
              {rows.length === 0 ? (
                <EmptyState compact title={t("agents.versionsIdentical")} />
              ) : (
                <DiffView rows={rows} />
              )}
            </>
          ) : (
            <pre className="artifact-content">{versionContent(artifact, right)}</pre>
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
            {t("agents.currentVersion", { current: artifact.versions.find((v) => v.id === artifact.current_version)?.version ?? "?", total: artifact.versions.length })}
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
