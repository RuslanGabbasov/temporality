/**
 * Обзор рабочей сессии (docs/worksessions.md §4.2).
 *
 * «Обзор должен отвечать на вопрос: что сейчас происходит с этой задачей и что
 * мне нужно сделать дальше?»
 *
 * Поэтому это не сводка всех сущностей, а ответ на два вопроса: что ждёт
 * решения человека и что уже готово. Порядок блоков повторяет приоритет из
 * §13.2: запросы и блокировки, затем изменения кода, затем результаты агентов,
 * затем состояние рабочих сред.
 *
 * Чего здесь намеренно нет (§4.2 прямо запрещает): полной трассы каждого агента,
 * потока мелких технических событий и списка всех активных агентов как главного
 * экрана. Техническая последовательность открывается по запросу, из трассы.
 */

import { useCallback, useMemo, useState } from "react";

import type { AgentRun, ExecutionNode } from "../../api/types";
import { Badge, Button, Icon, cx } from "../../design";
import { useLocale } from "../../i18n";
import { buildChangePicture, totalFiles, type ChangeStream } from "./changesModel";
import type { CheckoutGitState, SessionGitActivity } from "../../api/types";
import type { WaitingItem } from "../attention/aggregate";

export interface SessionOverviewProps {
  /** Запросы, требующие решения человека, — уже отобранные для этой сессии. */
  waiting: WaitingItem[];
  /** Запуски агентов сессии. */
  runs: AgentRun[];
  /** Общая картина изменений этой сессии. */
  streams: ChangeStream[];
  /** Всего файлов в работе. */
  fileCount: number;
  /** Состояние рабочих сред в контексте этой работы (§9). */
  nodes: ExecutionNode[];
  /** Перейти к изменениям. */
  onOpenChanges: () => void;
  /** Открыть диалог с агентом, который ждёт ответа. */
  onOpenDialog: (agentId?: string) => void;
  /** Ответить на запрос прямо здесь (§10). */
  onAnswer: (item: WaitingItem) => void;
  /** Открыть терминалы и состояние сред. */
  onOpenTerminals: () => void;
}

export function SessionOverview({
  waiting,
  runs,
  streams,
  fileCount,
  nodes,
  onOpenChanges,
  onOpenDialog,
  onAnswer,
  onOpenTerminals,
}: SessionOverviewProps) {
  const { t } = useLocale();
  const [showAllResults, setShowAllResults] = useState(false);

  const needsAnswer = useMemo(() => waiting.filter((item) => !item.resolved), [waiting]);
  const readyToReview = useMemo(() => runs.filter((run) => run.status === "completed"), [runs]);
  const working = useMemo(() => runs.filter((run) => run.status === "running"), [runs]);
  const changesNeedingReview = useMemo(
    () => streams.filter((stream) => stream.state === "needs-review" && stream.files.length > 0),
    [streams],
  );
  const conflicted = useMemo(() => streams.filter((stream) => stream.state === "conflicted"), [streams]);
  const localNode = nodes[0];
  const localAvailable = localNode?.connection_state === "connected";

  const openAgent = useCallback(
    (run: AgentRun) => onOpenDialog(run.agent_id),
    [onOpenDialog],
  );

  return (
    <div className="overview">
      {/* 1. Что ждёт решения человека — на первом месте (§13.2 п.4, §4.2). */}
      <section className="overview__block">
        <h3>{t("overview.happening")}</h3>
        {needsAnswer.length === 0 ? (
          <div className="overview__quiet">
            <p className="overview__quiet-title">{t("overview.nothingWaiting")}</p>
            <p className="muted">{t("overview.nothingWaitingHint")}</p>
          </div>
        ) : (
          needsAnswer.slice(0, 3).map((item) => (
            <article key={item.id} className="overview__row">
              <span className={cx("overview__icon", item.critical && "overview__icon--warn")} aria-hidden="true">
                <Icon name="sparkle" size={14} />
              </span>
              <div className="overview__body">
                <div className="overview__title">{item.title}</div>
                {item.detail !== undefined && item.detail !== "" && <div className="overview__sub">{item.detail}</div>}
                <div className="overview__actions">
                  <Button variant="primary" size="sm" onClick={() => onAnswer(item)}>
                    {t("overview.answer")}
                  </Button>
                  <Button variant="ghost" size="sm" onClick={() => onOpenDialog()}>
                    {t("overview.openDialog")}
                  </Button>
                </div>
              </div>
            </article>
          ))
        )}
      </section>

      {/* 2. Изменения кода: сколько потоков и что ждёт проверки (§13.2 п.3). */}
      <section className="overview__block">
        <h3>{t("overview.changes")}</h3>
        <article className="overview__row">
          <span className="overview__icon" aria-hidden="true">
            <Icon name="file" size={14} />
          </span>
          <div className="overview__body">
            <div className="overview__title">
              {t("overview.changesTitle", { streams: streams.length, files: fileCount })}
              {conflicted.length > 0 && (
                <Badge tone="danger">{t("overview.conflicts", { count: conflicted.length })}</Badge>
              )}
              {conflicted.length === 0 && changesNeedingReview.length > 0 && (
                <Badge tone="warning">{t("overview.needsReview", { count: changesNeedingReview.length })}</Badge>
              )}
            </div>
            <div className="overview__sub">
              {streams.length === 0
                ? t("overview.noStreams")
                : streams.map((stream) => stream.title).join(" · ")}
            </div>
          </div>
          <Button variant="secondary" size="sm" onClick={onOpenChanges}>
            {t("overview.openChanges")}
          </Button>
        </article>
      </section>

      {/* 3. Результаты агентов: что готово и ждёт проверки (§13.2 п.5). */}
      <section className="overview__block">
        <h3>{t("overview.results")}</h3>
        {readyToReview.length === 0 && working.length === 0 ? (
          <p className="muted overview__none">{t("overview.noResults")}</p>
        ) : (
          <>
            {(showAllResults ? readyToReview : readyToReview.slice(0, 2)).map((run) => (
              <article key={run.run_id} className="overview__row">
                <span className="overview__icon overview__icon--ok" aria-hidden="true">
                  <Icon name="check" size={14} />
                </span>
                <div className="overview__body">
                  <div className="overview__title">
                    {run.title === "" ? t("overview.agentWork") : run.title}
                    <Badge tone="success">{t("overview.readyToReview")}</Badge>
                  </div>
                  {run.error !== undefined && run.error !== "" && (
                    <div className="overview__sub overview__sub--error">{run.error}</div>
                  )}
                </div>
                <Button variant="secondary" size="sm" onClick={() => openAgent(run)}>
                  {t("overview.showDiff")}
                </Button>
              </article>
            ))}
            {working.map((run) => (
              <article key={run.run_id} className="overview__row">
                <span className="overview__icon" aria-hidden="true">
                  <Icon name="sparkle" size={14} />
                </span>
                <div className="overview__body">
                  <div className="overview__title">
                    {run.title === "" ? t("overview.agentWork") : run.title}
                    <Badge tone="neutral">{t("overview.working")}</Badge>
                  </div>
                </div>
                <Button variant="ghost" size="sm" onClick={() => openAgent(run)}>
                  {t("overview.openDialog")}
                </Button>
              </article>
            ))}
            {readyToReview.length > 2 && (
              <button type="button" className="overview__more" onClick={() => setShowAllResults((value) => !value)}>
                {showAllResults ? t("overview.collapse") : t("overview.moreResults", { count: readyToReview.length - 2 })}
              </button>
            )}
          </>
        )}
      </section>

      {/* 4. Состояние рабочих сред в контексте этой работы (§9). */}
      <section className="overview__block">
        <h3>{t("overview.workstations")}</h3>
        {localNode === undefined ? (
          <p className="muted overview__none">{t("overview.noWorkstation")}</p>
        ) : (
          <article className="overview__row">
            <span className={cx("overview__icon", !localAvailable && "overview__icon--warn")} aria-hidden="true">
              <Icon name="monitor" size={14} />
            </span>
            <div className="overview__body">
              <div className="overview__title">
                {localNode.name ?? localNode.host_user ?? localNode.owner}
                <Badge tone={localAvailable ? "success" : "warning"}>
                  {localAvailable ? t("overview.localAvailable") : t("overview.localUnavailable")}
                </Badge>
              </div>
              <div className="overview__sub">
                {localAvailable
                  ? t("overview.localTools", { tools: localNode.available_tools.join(", ") })
                  : t("overview.localUnavailableHint")}
              </div>
            </div>
            <Button variant="secondary" size="sm" onClick={onOpenTerminals}>
              {t("overview.openTerminals")}
            </Button>
          </article>
        )}
        {/* §9: недоступность локальной машины не разрушает контекст работы —
            агенты на сервере продолжают, и это видно здесь же. */}
        {!localAvailable && working.length > 0 && (
          <p className="overview__note">{t("overview.serverKeepsWorking")}</p>
        )}
      </section>
    </div>
  );
}

/** Сколько всего файлов в картине — используется и здесь, и в «Изменениях». */
export function overviewFileCount(git: CheckoutGitState | undefined, activity: SessionGitActivity | undefined): number {
  return totalFiles(buildChangePicture({ git, activity }));
}
