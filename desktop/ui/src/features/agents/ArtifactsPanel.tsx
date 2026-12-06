/**
 * Артефакты (§6.4): просмотр, сравнение версий построчно, комментарии,
 * согласование / отклонение / возврат на доработку, связи с задачами и workspace.
 */

import { useMemo, useState } from "react";

import type { Artifact, ArtifactKind, ArtifactReviewCommand, ArtifactReviewState } from "../../api/types";
import { Badge, Button, Card, EmptyState, Select, cx, formatTime } from "../../design";
import { diffLines, diffStats, type DiffRow } from "./artifactDiff";
import { versionContent } from "./api";

const KIND_TITLES: Record<ArtifactKind, string> = {
  document: "Документ",
  report: "Отчёт",
  code: "Код",
  image: "Изображение",
  table: "Таблица",
  structured_data: "Структурированные данные",
  plan: "План",
  check_result: "Результат проверки",
  evidence_package: "Evidence package",
};

const REVIEW_TITLES: Record<ArtifactReviewState, string> = {
  pending: "Ожидает согласования",
  approved: "Согласован",
  rejected: "Отклонён",
  changes_requested: "На доработке",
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
    return <EmptyState title="Артефактов пока нет" description="Результаты работы агентов появятся здесь." />;
  }

  const artifactComments = comments[artifact.id] ?? [];

  return (
    <div className="artifacts-panel">
      <aside className="artifact-list">
        <div className="thread-list__header">Артефакты</div>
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
              <Badge tone="neutral">{KIND_TITLES[item.kind]}</Badge>
              <Badge tone={REVIEW_TONES[item.review_state]}>{REVIEW_TITLES[item.review_state]}</Badge>
            </span>
          </button>
        ))}
      </aside>

      <section className="artifact-viewer">
        <header className="artifact-viewer__header">
          <div>
            <h2>{artifact.title}</h2>
            <div className="dialog-pane__meta">
              <Badge tone="neutral">{KIND_TITLES[artifact.kind]}</Badge>
              <Badge tone={REVIEW_TONES[artifact.review_state]}>{REVIEW_TITLES[artifact.review_state]}</Badge>
              {artifact.mime_type && <Badge tone="info">{artifact.mime_type}</Badge>}
              {artifact.size_bytes !== undefined && (
                <Badge tone="neutral">{Math.round(artifact.size_bytes / 1024)} КБ</Badge>
              )}
              <Badge tone="neutral">создал: {artifact.created_by ?? "—"}</Badge>
            </div>
          </div>
        </header>

        <div className="chip-row">
          {artifact.agent_task_id && <span className="chip">задача агента: {artifact.agent_task_id}</span>}
          {artifact.task_id && <span className="chip">задача: {artifact.task_id}</span>}
          {artifact.workspace_id && <span className="chip">workspace: {artifact.workspace_id}</span>}
        </div>

        <Card
          title="Версии"
          actions={
            <div className="chip-row">
              <Button size="sm" variant="secondary" onClick={() => setCompare(!compare)}>
                {compare ? "Скрыть сравнение" : "Сравнить версии"}
              </Button>
            </div>
          }
        >
          <div className="version-controls">
            <Select
              label="Левая версия"
              value={left}
              options={versionOptions}
              onValueChange={setLeftVersion}
            />
            <Select
              label="Правая версия"
              value={right}
              options={versionOptions}
              onValueChange={setRightVersion}
            />
          </div>
          {compare ? (
            <>
              <p className="muted">
                Изменения: +{stats.added} / −{stats.removed} (без изменений: {stats.unchanged})
              </p>
              {rows.length === 0 ? (
                <EmptyState compact title="Версии идентичны" />
              ) : (
                <DiffView rows={rows} />
              )}
            </>
          ) : (
            <pre className="artifact-content">{versionContent(artifact, right)}</pre>
          )}
        </Card>

        <Card title="Согласование" subtitle="Approve / Reject / Request Changes (§6.4)">
          <textarea
            className="composer__input"
            placeholder="Комментарий к решению (необязательно)"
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
              Согласовать
            </Button>
            <Button
              variant="danger"
              onClick={() => {
                onReview(artifact, "reject", reviewComment);
                setReviewComment("");
              }}
            >
              Отклонить
            </Button>
            <Button
              variant="secondary"
              onClick={() => {
                onReview(artifact, "request_changes", reviewComment);
                setReviewComment("");
              }}
            >
              Вернуть на доработку
            </Button>
          </div>
          <p className="muted">
            Текущая версия v
            {artifact.versions.find((v) => v.id === artifact.current_version)?.version ?? "?"} из{" "}
            {artifact.versions.length}
          </p>
        </Card>

        <Card title={`Комментарии (${artifactComments.length})`}>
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
            placeholder="Добавить комментарий…"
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
                  { author: "Вы", text: comment.trim(), created_at: new Date().toISOString() },
                ],
              }));
              setComment("");
            }}
          >
            Добавить комментарий
          </Button>
        </Card>
      </section>
    </div>
  );
}
