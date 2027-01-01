/**
 * Отдельное окно согласования артефакта (многооконность рабочего места).
 *
 * Артефакт больше не зажат в строке очереди внимания: окно без навигационных
 * панелей — документ на всю высоту, сверху тулбар «прочитать — расставить
 * примечания — согласовать — закрыть», справа индекс примечаний. Примечания
 * к фрагментам — та же модель, что в вебе (§6.4): выделение текста → вердикт
 * → комментарий; решение уходит тем же маршрутом, что и из очереди
 * (`review_artifact`), чтобы у артефакта не появилось второго состояния.
 */

import { useEffect, useRef, useState, type ReactNode } from "react";

import {
  AnnotationList,
  AnnotationNotePopover,
  FragmentNotePopup,
  OutlineTree,
  type AnnotationKind,
  type OutlineIconProps,
} from "@temporality/ui-core";
import { Badge, Button, Icon, Markdown, cx } from "../../design";
import { useLocale } from "../../i18n";
import { currentWindowLabel } from "../../app/windowRoute";
import { loadArtifact } from "../agent/api";
import { useArtifactAnnotations } from "../agent/useArtifactAnnotations";
import { useArtifactProject } from "./useArtifactProject";
import { reviewArtifactQuick } from "./api";
import type { Artifact, ArtifactAnnotation } from "../../api/types";
import "./review.css";

export interface ReviewWindowProps {
  artifactId: string;
}

const KIND_LABEL_KEYS: Record<AnnotationKind, "artifacts.annotationApprove" | "artifacts.annotationChange" | "artifacts.annotationComment" | "artifacts.annotationReject"> = {
  approve: "artifacts.annotationApprove",
  change: "artifacts.annotationChange",
  comment: "artifacts.annotationComment",
  reject: "artifacts.annotationReject",
};

const KIND_ICONS: Record<AnnotationKind, ReactNode> = {
  approve: <Icon name="check" size={15} />,
  change: <Icon name="pencil" size={15} />,
  comment: <Icon name="file" size={15} />,
  reject: <Icon name="close" size={15} />,
};

/** Шеврон оглавления: ui-core ждёт узкий проп-тип (size/style), десктопный
 *  Icon требует name — адаптер связывает типы без лишнего перемонтирования. */
function OutlineChevron(props: OutlineIconProps): ReactNode {
  return <Icon name="chevronRight" size={props.size} style={props.style} />;
}

export function ReviewWindow({ artifactId }: ReviewWindowProps) {
  const { t } = useLocale();
  const [artifact, setArtifact] = useState<Artifact | null>(null);
  const [versionId, setVersionId] = useState<string | undefined>();
  const [error, setError] = useState<string | undefined>();
  const [decideError, setDecideError] = useState<string | undefined>();
  const [busy, setBusy] = useState(false);
  // Примечания скрыты по умолчанию: сначала человек читает документ, индекс
  // раскрывает из самой панели (как у оглавления), а не из тулбара решений.
  const [notesOpen, setNotesOpen] = useState(false);
  const bodyRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    let cancelled = false;
    void loadArtifact(artifactId)
      .then((loaded) => {
        if (cancelled) return;
        if (loaded === null) {
          setError(t("review.loadFailed", { error: "not found" }));
          return;
        }
        setArtifact(loaded);
        setVersionId(loaded.current_version);
      })
      .catch((err: unknown) => {
        if (!cancelled) setError(t("review.loadFailed", { error: err instanceof Error ? err.message : String(err) }));
      });
    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [artifactId]);

  const versions = artifact?.versions ?? [];
  const shown = versions.find((version) => version.id === versionId) ?? versions[versions.length - 1];
  const content = shown?.summary ?? artifact?.content ?? artifact?.description ?? "";

  const notes = useArtifactAnnotations({
    artifactId,
    version: artifact === null ? undefined : versionForAnnotations(artifact),
    content,
    bodyRef,
    enabled: artifact !== null,
  });
  // Картинки /workspace/… в теле читаются из хранилища проекта задачи.
  const project = useArtifactProject(artifact);

  const decide = async (action: "approve" | "reject" | "request_changes"): Promise<void> => {
    if (artifact === null || busy) return;
    setBusy(true);
    setDecideError(undefined);
    try {
      await reviewArtifactQuick(artifact, action);
      // Решение ушло — окно своё отработало: закрываемся, очередь внимания в
      // главном окне обновится сама (сторе общий серверный refresh).
      await closeReviewWindow();
    } catch (err) {
      setDecideError(t("review.decideFailed", { error: err instanceof Error ? err.message : String(err) }));
    } finally {
      setBusy(false);
    }
  };

  const noteMeta = (item: ArtifactAnnotation): string =>
    [item.created_by, formatClock(item.created_at)].filter(Boolean).join(" · ");

  if (error !== undefined) {
    return (
      <div className="review">
        <div className="error-banner" role="alert">{error}</div>
      </div>
    );
  }
  if (artifact === null) {
    return (
      <div className="review">
        <p className="muted">…</p>
      </div>
    );
  }

  // created_by — id пользователя; когда человек не определён, kernel кладёт
  // сюда id рана фонового задания вида bgtask-…-run (desktop_artifacts.go):
  // машинный id в подписи артефакта не показываем.
  const author =
    artifact.created_by !== undefined && !isRunIdLike(artifact.created_by) ? artifact.created_by : undefined;

  return (
    <div className="review">
      <header className="review__bar">
        <div className="review__bar-title">
          <strong>{artifact.title}</strong>
          <div className="review__bar-meta">
            <Badge tone="neutral">{t(`artifactKind.${artifact.kind}` as never)}</Badge>
            <span>{formatDateTime(artifact.created_at)}</span>
            {author !== undefined && <span>{author}</span>}
          </div>
        </div>
        <div className="review__bar-actions">
          {versions.length > 1 && (
            <div className="review__versions" role="tablist" aria-label={t("attention.versions")}>
              {versions.map((version, index) => (
                <button
                  key={version.id}
                  type="button"
                  role="tab"
                  aria-selected={version.id === (shown?.id ?? versionId)}
                  className={cx("review__version", version.id === (shown?.id ?? versionId) && "review__version--active")}
                  onClick={() => setVersionId(version.id)}
                >
                  {t("attention.version", { number: version.version ?? index + 1 })}
                </button>
              ))}
            </div>
          )}
          <Button size="sm" variant="primary" disabled={busy} onClick={() => void decide("approve")}>
            {t("attention.approve")}
          </Button>
          <Button size="sm" variant="secondary" disabled={busy} onClick={() => void decide("request_changes")}>
            {t("attention.requestChanges")}
          </Button>
          <Button size="sm" variant="danger" disabled={busy} onClick={() => void decide("reject")}>
            {t("attention.reject")}
          </Button>
          <Button size="sm" variant="ghost" onClick={() => void closeReviewWindow()}>
            {t("review.close")}
          </Button>
        </div>
      </header>

      {decideError !== undefined && <div className="error-banner" role="alert">{decideError}</div>}

      <div className="review__body">
        {/* Вспомогательные панели — по бокам от текста: оглавление слева,
            примечания справа. */}
        <OutlineTree
          content={content}
          rootRef={bodyRef}
          title={t("review.outline")}
          toggleHint={t("review.outlineToggle")}
          Icon={OutlineChevron}
        />
        <article className="review__content" ref={bodyRef}>
          <Markdown content={content} project={project} />
        </article>
        {notesOpen ? (
          <aside className="review__rail">
            <button
              type="button"
              className="review__rail-toggle"
              title={t("review.hideNotes")}
              aria-label={t("review.hideNotes")}
              onClick={() => setNotesOpen(false)}
            >
              <Icon name="chevronRight" size={14} />
            </button>
            <AnnotationList
              items={notes.items}
              activeId={notes.activeId}
              title={t("review.notes", { count: notes.items.length })}
              kindLabel={(kind) => t(KIND_LABEL_KEYS[kind as AnnotationKind])}
              meta={noteMeta}
              onSelect={notes.focus}
              renderActions={(item) => (
                <button
                  type="button"
                  className="review__note-delete"
                  aria-label={t("review.deleteNote")}
                  onClick={() => void notes.remove(item.id)}
                >
                  <Icon name="trash" size={13} />
                </button>
              )}
            />
          </aside>
        ) : (
          <aside className="review__rail review__rail--collapsed">
            <button
              type="button"
              className="review__rail-toggle"
              title={t("review.notes", { count: notes.items.length })}
              aria-label={t("review.showNotes")}
              onClick={() => setNotesOpen(true)}
            >
              <Icon name="chevronRight" size={14} style={{ transform: "rotate(180deg)" }} />
            </button>
          </aside>
        )}
      </div>

      {notes.menu !== null && (
        <FragmentNotePopup
          menu={notes.menu}
          draft={notes.draft}
          setDraft={notes.setDraft}
          kindLabel={(kind) => t(KIND_LABEL_KEYS[kind])}
          icons={KIND_ICONS}
          renderField={(field, value, onChange) => (
            <textarea
              className="artifact-annotation-field"
              value={value}
              placeholder={field === "replacement" ? t("review.replacementPlaceholder") : t("review.notePlaceholder")}
              onChange={(event) => onChange(event.target.value)}
              autoFocus
            />
          )}
        >
          {notes.draft !== null && (
            <div className="review__note-actions">
              <Button size="sm" variant="primary" disabled={notes.busy} onClick={() => void notes.saveDraft()}>
                {t("review.saveNote")}
              </Button>
              <Button size="sm" variant="ghost" onClick={() => notes.setDraft(null)}>
                {t("review.discardNote")}
              </Button>
            </div>
          )}
        </FragmentNotePopup>
      )}

      {notes.activeItem !== undefined && notes.anchor !== null && (
        <AnnotationNotePopover
          item={notes.activeItem}
          anchor={notes.anchor}
          kindLabel={t(KIND_LABEL_KEYS[notes.activeItem.kind as AnnotationKind])}
          meta={noteMeta(notes.activeItem)}
        >
          <div className="review__note-actions">
            <Button
              size="sm"
              variant="ghost"
              onClick={() => {
                const active = notes.activeItem;
                if (active !== undefined) void notes.remove(active.id);
              }}
            >
              <Icon name="trash" size={13} />
              {t("review.deleteNote")}
            </Button>
          </div>
        </AnnotationNotePopover>
      )}
    </div>
  );
}

/** Закрыть это окно согласования (label окно знает у Tauri). */
async function closeReviewWindow(): Promise<void> {
  const { closeCurrentWindow } = await import("../storage/api");
  // mock/тесты без Tauri: окно не закрывается — решение уже отправлено.
  await closeCurrentWindow(currentWindowLabel()).catch(() => undefined);
}

/** «12:47» из ISO-даты; неразобранная дата — пустая строка. */
function formatClock(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
}

/** «27.12.2026, 11:00» из ISO-даты; неразобранная дата — пустая строка. */
function formatDateTime(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleString([], {
    day: "2-digit",
    month: "2-digit",
    year: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });
}

/** id рана фонового задания (bgtask-…-run) — машинный, в интерфейсе не нужен. */
function isRunIdLike(value: string): boolean {
  return value.startsWith("bgtask-") || value.endsWith("-run");
}

/** Номер версии для примечаний. У артефактов, созданных до версионирования,
 *  versions пуст, но ядро хранит номер в current_version («v2» → 2) и
 *  принимает примечания по текущему номеру — как веб (selected?.version ?? 1).
 *  Без этого фолбэка version === undefined и селект-меню примечаний молча
 *  не включается: выделение есть, а меню не появляется. */
export function versionForAnnotations(artifact: Artifact): number {
  const versions = artifact.versions ?? [];
  const fromVersions =
    versions.find((version) => version.id === artifact.current_version)?.version ?? versions[versions.length - 1]?.version;
  if (fromVersions !== undefined) return fromVersions;
  const match = /^v?(\d+)$/.exec(artifact.current_version);
  return match !== null ? Number(match[1]) : 1;
}
