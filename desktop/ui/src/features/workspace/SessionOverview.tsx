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

import { useCallback, useEffect, useMemo, useState } from "react";

import type { AgentRun, AgentRunDetail, ExecutionNode } from "../../api/types";
import { Badge, Button, Icon, Markdown, cx } from "../../design";
import { useLocale } from "../../i18n";
import { buildChangePicture, totalFiles, type ChangeStream } from "./changesModel";
import type { CheckoutGitState, SessionGitActivity } from "../../api/types";
import type { WaitingItem } from "../attention/aggregate";
import { loadAgentRunDetail } from "../agent/api";
import { RunTraceList } from "../agent/RunTrace";

export interface SessionOverviewProps {
  /** Запросы, требующие решения человека, — уже отобранные для этой сессии. */
  waiting: WaitingItem[];
  /** Запуски агентов этой сессии — уже отобранные, не все запуски пользователя. */
  runs: AgentRun[];
  /** Общая картина изменений этой сессии. */
  streams: ChangeStream[];
  /** Всего файлов в работе. */
  fileCount: number;
  /** Состояние рабочих сред в контексте этой работы (§9). */
  nodes: ExecutionNode[];
  /** Перейти к изменениям. */
  onOpenChanges: () => void;
  /** Открыть диалог сессии по его id. */
  onOpenDialog: (dialogId?: string) => void;
  /** Диалог, которому принадлежит запуск (по связи «сообщение → запуск»). */
  dialogForRun?: (runId: string) => string | undefined;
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
  dialogForRun,
  onAnswer,
  onOpenTerminals,
}: SessionOverviewProps) {
  const { t } = useLocale();
  const [showAllResults, setShowAllResults] = useState(false);
  // Раскрытый результат: его итог и трасса. Клик по результату обязан
  // открывать содержимое, а не пустой диалог (§8.2 «переход от результата к
  // работе агента»).
  const [openRun, setOpenRun] = useState<string | undefined>();
  const [runDetail, setRunDetail] = useState<AgentRunDetail | null>(null);

  const needsAnswer = useMemo(() => waiting.filter((item) => !item.resolved), [waiting]);
  const readyToReview = useMemo(() => runs.filter((run) => run.status === "completed"), [runs]);
  const blocked = useMemo(() => runs.filter((run) => run.status === "blocked"), [runs]);
  const working = useMemo(() => runs.filter((run) => run.status === "running"), [runs]);
  const changesNeedingReview = useMemo(
    () => streams.filter((stream) => stream.state === "needs-review" && stream.files.length > 0),
    [streams],
  );
  const conflicted = useMemo(() => streams.filter((stream) => stream.state === "conflicted"), [streams]);
  const localNode = nodes[0];
  const localAvailable = localNode?.connection_state === "connected";

  /**
   * Открыть результат: диалог, которому принадлежит запуск, а если диалога
   * нет — сам результат с трассой. Пустого экрана не бывает ни в одном из
   * случаев.
   */
  const openAgent = useCallback(
    (run: AgentRun) => {
      const dialogId = dialogForRun?.(run.run_id) ?? (run.task_id !== undefined ? dialogForRun?.(run.task_id) : undefined);
      if (dialogId !== undefined && dialogId !== "") {
        onOpenDialog(dialogId);
        return;
      }
      setOpenRun((current) => (current === run.run_id ? undefined : run.run_id));
    },
    [dialogForRun, onOpenDialog],
  );

  // Трасса раскрытого результата читается по требованию (§8.2).
  useEffect(() => {
    if (openRun === undefined) {
      setRunDetail(null);
      return;
    }
    let cancelled = false;
    void loadAgentRunDetail(openRun).then((loaded) => {
      if (!cancelled) setRunDetail(loaded);
    });
    return () => {
      cancelled = true;
    };
  }, [openRun]);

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
        {readyToReview.length === 0 && blocked.length === 0 && working.length === 0 ? (
          <p className="muted overview__none">{t("overview.noResults")}</p>
        ) : (
          <>
            {blocked.map((run) => (
              <article key={run.run_id} className="overview__row">
                <span className="overview__icon overview__icon--warn" aria-hidden="true">
                  <Icon name="sparkle" size={14} />
                </span>
                <div className="overview__body">
                  <div className="overview__title">
                    {run.title === "" ? t("overview.agentWork") : run.title}
                    <Badge tone="warning" title={run.error}>
                      {t("agentStatus.awaiting_approval")}
                    </Badge>
                  </div>
                  {run.error !== undefined && run.error !== "" && (
                    <div className="overview__sub overview__sub--warn">{run.error}</div>
                  )}
                  {openRun === run.run_id && <RunOutcome run={run} detail={runDetail} />}
                </div>
                <Button variant="secondary" size="sm" onClick={() => openAgent(run)}>
                  {openRun === run.run_id ? t("overview.collapseRun") : t("overview.openDialog")}
                </Button>
              </article>
            ))}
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
                  {openRun === run.run_id && <RunOutcome run={run} detail={runDetail} />}
                </div>
                <Button variant="secondary" size="sm" onClick={() => openAgent(run)}>
                  {openRun === run.run_id ? t("overview.collapseRun") : t("overview.showDiff")}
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
                  {openRun === run.run_id && <RunOutcome run={run} detail={runDetail} />}
                </div>
                <Button variant="ghost" size="sm" onClick={() => openAgent(run)}>
                  {openRun === run.run_id ? t("overview.collapseRun") : t("overview.openDialog")}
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

/**
 * Итог работы агента и его трасса (§8.2 «переход от результата к работе»).
 *
 * Клик по результату обязан открывать содержимое, а не пустой диалог: здесь
 * видно, чем кончилась работа и что агент делал. Трасса рисуется тем же
 * готовым рендером, что и в «Работе агентов», — с человеческими названиями
 * шагов, сворачиваемыми ходами и подробностями (§8.2 «не дублировать трассу
 * в нескольких местах»).
 */
function RunOutcome({ run, detail }: { run: AgentRun; detail: AgentRunDetail | null }) {
  const { t } = useLocale();
  const trace = detail?.trace ?? [];

  return (
    <div className="overview__outcome">
      {detail?.answer !== undefined && detail.answer !== "" && (
        /* Итоговый ответ модели — разметкой, как и в «Работе агентов». */
        <Markdown content={detail.answer} className="overview__summary" />
      )}
      {run.error !== undefined && run.error !== "" && (
        <p className="overview__sub overview__sub--error">{run.error}</p>
      )}
      {/* Подробная трасса — тот же готовый рендер, что и в «Работе агентов»
          (§13.3 «трассировку переиспользовать», §8.2 «не дублировать трассу в
          нескольких местах»). Раньше здесь был голый список типов событий. */}
      {trace.length === 0 ? (
        <p className="muted">{t("overview.runNoSteps")}</p>
      ) : (
        <RunTraceList trace={trace} truncated={detail?.trace_truncated} project={run.project} />
      )}
    </div>
  );
}
