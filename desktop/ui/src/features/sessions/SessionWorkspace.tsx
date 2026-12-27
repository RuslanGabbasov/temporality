/**
 * Рабочее пространство сессии (§3.3) — то, куда человек попадает, открыв
 * сессию. Это не набор панелей мониторинга, а контекст работы:
 *
 * - краткое актуальное состояние сессии;
 * - основной рабочий диалог (или возможность начать новый);
 * - доступ к связанным задачам и результатам;
 * - ненавязчивая индикация того, что происходит без участия человека.
 *
 * Технические подробности открываются по контекстным действиям: нажал на
 * результат — увидел артефакт; нажал на ошибку — увидел диалог с диагностикой.
 * Диалоги сессии показывает тот же `DialogWorkspace`, суженный до диалогов
 * этой сессии, — отдельной реализации переписки здесь нет.
 */

import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import type {
  Agent,
  AgentRun,
  AgentTask,
  Artifact,
  ExecutionTarget,
  HITLRequestWithContext,
  MemberChange,
  Project,
  ProjectRepository,
  SagaBrief,
  SessionMember,
  Task,
  WorkSession,
} from "../../api/types";
import { Badge, Button, Card, EmptyState, Spinner, cx } from "../../design";
import type { MessageKey } from "../../i18n";
import { useLocale } from "../../i18n";
import { loadAgentTasks, loadAgentRuns, loadAgents, loadArtifacts, loadArtifact } from "../agents/api";
import { DialogWorkspace } from "../agents/DialogWorkspace";
import { DialogSwitcher } from "./DialogSwitcher";
import { listTargets } from "../execution/targetsApi";
import { listProjectRepositories } from "../repos/api";
import { SessionEnvironments } from "./SessionEnvironments";
import {
  buildSessionDigest,
  buildSessionWorkState,
  hasDigestContent,
  hasWorkStateDetails,
  type DigestPart,
  type DigestPartKind,
  type SessionDigest,
  type SessionStateItem,
} from "./workState";
import {
  addSessionMember,
  addWorkSessionLink,
  getWorkSession,
  listMemberChanges,
  listSessionMembers,
  removeSessionMember,
  removeWorkSessionLink,
  sessionGitActivity,
  summarizeWorkSession,
  updateWorkSession,
} from "./api";
import {
  dialogIdsOf,
  linksOfKind,
  loadPersonalState,
  savePersonalState,
  sessionCardView,
  taskIdsOf,
} from "./sessionsModel";
import { getDesktopClient } from "../../api/client";
import { inspectCheckout, listCheckouts, checkoutDiff, listRepoWorktrees, checkApplyPatch, applyPatch } from "../repos/api";
import type {
  CheckoutDiff,
  CheckoutGitState,
  PatchCheck,
  PatchApplyResult,
  RepoWorktree,
  SessionGitActivity,
  SessionSummary,
} from "../../api/types";
import { checkoutStateView } from "./checkoutState";
import {
  detectCheckoutChanges,
  loadCheckoutSnapshot,
  saveCheckoutSnapshot,
  snapshotOf,
  type CheckoutChange,
} from "./checkoutChanges";
import {
  collectSessionChanges,
  groupSessionChanges,
  hasSessionChanges,
  type SessionChange,
} from "./sessionRestore";
import "./sessions.css";

/** Человеческая формулировка изменения (§4.3): не код события, а что случилось. */
function changeLabel(change: SessionChange, translate: (key: MessageKey, vars?: Record<string, string | number>) => string): string {
  const keys: Record<SessionChange["kind"], MessageKey> = {
    run_completed: "sessions.change.runCompleted",
    run_failed: "sessions.change.runFailed",
    run_stopped: "sessions.change.runStopped",
    run_running: "sessions.change.runRunning",
    run_blocked: "sessions.change.runBlocked",
    result_appeared: "sessions.change.resultAppeared",
    human_request: "sessions.change.humanRequest",
    work_item_changed: "sessions.change.workItemChanged",
    decision_made: "sessions.change.decisionMade",
    member_action: "sessions.change.memberAction",
    repository_changed: "sessions.change.repositoryChanged",
  };
  return translate(keys[change.kind], { title: change.title });
}

/** Группа картины работы (§8): пустая группа не рисуется. */
function WorkStateGroup({
  title,
  items,
  groupId,
  focused,
}: {
  title: string;
  items: SessionStateItem[];
  groupId?: string;
  focused?: boolean;
}) {
  if (items.length === 0) return null;
  return (
    <div
      className={cx(
        "session-workspace__workstate-group",
        focused === true && "session-workspace__workstate-group--focused",
      )}
      data-workstate-group={groupId}
    >
      <h3>{title}</h3>
      <ul className="session-workspace__items">
        {items.map((item) => (
          <li key={`${item.ref.kind}-${item.ref.id}`} className="session-workspace__item">
            <span>{item.title}</span>
            {item.detail !== undefined && <span className="muted">{item.detail}</span>}
          </li>
        ))}
      </ul>
    </div>
  );
}

/**
 * Куда ведёт часть сводки (§7.3 «Подробная картина доступна по запросу»):
 * каждая часть открывает подробность именно о себе, а не общий обзор.
 */
type WorkStateGroupId = "results" | "openQuestions" | "activeRuns" | "awaitingReview";

const DIGEST_KEYS: Record<DigestPartKind, MessageKey> = {
  running: "sessions.digest.running",
  done: "sessions.digest.done",
  blocked: "sessions.digest.blocked",
  questions: "sessions.digest.questions",
  review: "sessions.digest.review",
};

const DIGEST_TITLES: Record<DigestPartKind, MessageKey> = {
  running: "sessions.digest.runningHint",
  done: "sessions.digest.doneHint",
  blocked: "sessions.digest.blockedHint",
  questions: "sessions.digest.questionsHint",
  review: "sessions.digest.reviewHint",
};

/** Какая группа подробностей отвечает за часть сводки. */
const DIGEST_GROUP: Partial<Record<DigestPartKind, WorkStateGroupId>> = {
  running: "activeRuns",
  done: "results",
  questions: "openQuestions",
  review: "awaitingReview",
};

/**
 * Компактная смысловая сводка сессии (§7.3): что идёт само и что требует
 * участия человека, человеческими формулировками. Подробности — по нажатию.
 */
function SessionDigestBar({
  digest,
  onPart,
}: {
  digest: SessionDigest;
  onPart: (kind: DigestPartKind) => void;
}) {
  const { t } = useLocale();
  const render = (parts: DigestPart[]) =>
    parts.map((part) => (
      <button
        key={part.kind}
        type="button"
        className={cx("session-digest__part", `session-digest__part--${part.kind}`)}
        title={t(DIGEST_TITLES[part.kind])}
        onClick={() => onPart(part.kind)}
      >
        {t(DIGEST_KEYS[part.kind], { count: part.count })}
      </button>
    ));
  return (
    <section className="session-digest" aria-label={t("sessions.digest.label")}>
      {digest.progress.length > 0 && (
        <div className="session-digest__group">
          <span className="session-digest__caption">{t("sessions.digest.now")}</span>
          {render(digest.progress)}
        </div>
      )}
      {digest.attention.length > 0 && (
        <div className="session-digest__group session-digest__group--attention">
          <span className="session-digest__caption">{t("sessions.digest.needsYou")}</span>
          {render(digest.attention)}
        </div>
      )}
    </section>
  );
}

/** Форма добавления участника сессии (§2.2): состав задаётся явно. */
function AddMemberForm({ onAdd }: { onAdd: (userId: string) => void }) {
  const { t } = useLocale();
  const [value, setValue] = useState("");
  return (
    <div className="session-workspace__checkout-actions">
      <input
        className="session-create__project"
        value={value}
        onChange={(event) => setValue(event.target.value)}
        placeholder={t("sessions.members.addPlaceholder")}
        aria-label={t("sessions.members.addLabel")}
      />
      <Button
        size="sm"
        variant="secondary"
        onClick={() => {
          onAdd(value);
          setValue("");
        }}
      >
        {t("sessions.members.add")}
      </Button>
    </div>
  );
}

export interface SessionWorkspaceProps {
  /** Сессия, которую открыли. */
  sessionId: string;
  projects: Project[];
  sagas?: SagaBrief[];
  onBack: () => void;
  /** Диалог, к которому перейти при открытии (переход из центра активности, §5.4). */
  initialDialogId?: string;
  /** Открыть артефакт (результат работы агента) в общем просмотрщике. */
  onOpenArtifact?: (id: string) => void;
  /** Открыть центр активности: из сводки туда ведут открытые вопросы (§7.3). */
  onOpenActivity?: () => void;
}

export function SessionWorkspace({
  sessionId,
  projects,
  sagas = [],
  onBack,
  initialDialogId,
  onOpenArtifact,
  onOpenActivity,
}: SessionWorkspaceProps) {
  const { t } = useLocale();
  const [current, setCurrent] = useState<WorkSession | undefined>(undefined);
  const [agentTasks, setAgentTasks] = useState<AgentTask[]>([]);
  const [artifacts, setArtifacts] = useState<Artifact[]>([]);
  const [agents, setAgents] = useState<Agent[]>([]);
  const [tasks, setTasks] = useState<Task[]>([]);
  const [draftIds, setDraftIds] = useState<string[]>([]);
  // Черновики читаются в reload() — он не должен зависеть от draftIds в
  // замыкании, поэтому держим актуальный список в ref.
  const draftIdsRef = useRef<string[]>([]);
  draftIdsRef.current = draftIds;
  const [selectedDialogId, setSelectedDialogId] = useState<string | undefined>();
  const [linkDialogOpen, setLinkDialogOpen] = useState(false);
  const [relatedOpen, setRelatedOpen] = useState(false);
  // Контекст сессии — по требованию. Раньше над диалогом выстраивались десять
  // блоков (участники, сводка, рабочие копии, среды, картина работы, обобщение,
  // связанная работа, git…), и до самой работы приходилось скроллить через них
  // все. Теперь сессия открывается сразу в диалог, а всё остальное раскрывается
  // одним переключателем «Контекст».
  const [contextOpen, setContextOpen] = useState(false);
  // Группа подробностей, к которой привела сводка (§7.3): она подсвечивается
  // и прокручивается, чтобы человек попадал в нужное место, а не в обзор.
  const [workStateFocus, setWorkStateFocus] = useState<WorkStateGroupId | undefined>();
  const [error, setError] = useState<string | undefined>();
  const [loading, setLoading] = useState(true);
  // Переименование сессии на месте: опечатка в названии не повод заводить
  // новую сессию — название правится кликом по нему.
  const [renaming, setRenaming] = useState(false);
  const [renameValue, setRenameValue] = useState("");
  const [renameBusy, setRenameBusy] = useState(false);
  // Восстановление сессии (§11): что изменилось с последнего посещения и как
  // там рабочие копии. Обновляется постепенно (§11.3) — сводка собирается из
  // того, что уже пришло, и дописывается по мере актуализации.
  const [checkoutStates, setCheckoutStates] = useState<CheckoutGitState[]>([]);
  const [checkoutsChecking, setCheckoutsChecking] = useState(false);
  // Копии, состояние которых прочитать не удалось (§11.3): сбой одной копии не
  // блокирует сессию, но и не прячется — человек должен знать, что её не
  // проверили, иначе «всё в порядке» будет неправдой.
  const [checkoutFailures, setCheckoutFailures] = useState<string[]>([]);
  const [restoreReady, setRestoreReady] = useState(false);
  // Момент прошлого посещения (§11): фиксируется ОДИН раз при открытии, иначе
  // сохранение нового момента обнулило бы сводку «пока вас не было» прямо на
  // глазах у человека.
  const [seenBefore, setSeenBefore] = useState<string | undefined>();
  // Изменения копий с прошлого осмотра (§6.3) и подробности по запросу:
  // worktree репозитория и diff открываются контекстным действием (§9.2).
  const [checkoutChanges, setCheckoutChanges] = useState<Record<string, CheckoutChange[]>>({});
  const [worktrees, setWorktrees] = useState<Record<string, RepoWorktree[]>>({});
  const [openDiff, setOpenDiff] = useState<string | undefined>();
  const [diff, setDiff] = useState<CheckoutDiff | undefined>();
  const [diffLoading, setDiffLoading] = useState(false);
  // Git-активность агентов (§6.4): что агент изменил, где и с каким итогом.
  const [gitActivity, setGitActivity] = useState<SessionGitActivity | undefined>();
  const [gitActivityOpen, setGitActivityOpen] = useState(false);
  // Запуски и запросы к человеку для картины работы (§8) и сводки (§4.1).
  const [agentRuns, setAgentRuns] = useState<AgentRun[]>([]);
  const [hitlRequests, setHitlRequests] = useState<HITLRequestWithContext[]>([]);
  // Смысловое обобщение моделью (§8.1) — только по запросу человека.
  const [summary, setSummary] = useState<SessionSummary | undefined>();
  const [summaryBusy, setSummaryBusy] = useState(false);
  // Участники сессии (§2.2) и изменения коллег (§4.1): состав общий для
  // команды, и человеку видно, кто ещё работает над этой же сессией.
  const [members, setMembers] = useState<SessionMember[]>([]);
  const [memberChanges, setMemberChanges] = useState<MemberChange[]>([]);
  const [membersOpen, setMembersOpen] = useState(false);
  const [repositories, setRepositories] = useState<ProjectRepository[]>([]);
  const [linkingRepository, setLinkingRepository] = useState(false);
  const [linkingEnvironment, setLinkingEnvironment] = useState(false);
  const [availableTargets, setAvailableTargets] = useState<ExecutionTarget[]>([]);
  // Запуски и запросы к человеку для картины работы (§8) и сводки (§4.1).
  // совместимости, потом применение. Конфликт показывается причиной —
  // локальная работа человека не перезаписывается никогда.
  const [applyTarget, setApplyTarget] = useState<string | undefined>();
  const [applyResult, setApplyResult] = useState<PatchApplyResult | undefined>();
  const [patchCheck, setPatchCheck] = useState<PatchCheck | undefined>();
  const [applyBusy, setApplyBusy] = useState(false);

  /** Готовит применение: читает результат агента и проверяет совместимость. */
  const prepareApply = useCallback(async (artifactId: string, checkoutPath: string) => {
    setApplyBusy(true);
    setApplyResult(undefined);
    setPatchCheck(undefined);
    setApplyTarget(checkoutPath);
    try {
      const artifact = await loadArtifact(artifactId);
      const patch = artifact?.content ?? "";
      if (patch.trim() === "") {
        setPatchCheck({ path: checkoutPath, clean: false, reason: t("sessions.apply.noContent"), files: [] });
        return;
      }
      setPatchCheck(await checkApplyPatch(checkoutPath, patch));
    } catch (err) {
      setPatchCheck({ path: checkoutPath, clean: false, reason: err instanceof Error ? err.message : String(err), files: [] });
    } finally {
      setApplyBusy(false);
    }
  }, [t]);

  /** Применяет уже проверенный результат в рабочую копию. */
  const confirmApply = useCallback(async (artifactId: string) => {
    if (applyTarget === undefined) return;
    setApplyBusy(true);
    try {
      const artifact = await loadArtifact(artifactId);
      const result = await applyPatch(applyTarget, artifact?.content ?? "");
      setApplyResult(result);
      if (result.applied) setPatchCheck(undefined);
    } catch (err) {
      setApplyResult({ path: applyTarget, applied: false, files: [], reason: err instanceof Error ? err.message : String(err) });
    } finally {
      setApplyBusy(false);
    }
  }, [applyTarget]);

  // Персональное состояние рабочего места (§2.2, §9.4): выбранный диалог
  // переживает уход из сессии и возврат в неё. Переход из центра активности
  // (§5.4) ведёт сразу к своему диалогу — он важнее сохранённого.
  useEffect(() => {
    const personal = loadPersonalState(sessionId);
    setSelectedDialogId(initialDialogId ?? personal.dialogId);
    setRelatedOpen(personal.detailsOpen ?? false);
    setSeenBefore(personal.lastSeenAt);
  }, [sessionId, initialDialogId]);

  const reload = useCallback(async () => {
    // §11.3 «Постепенная актуализация»: сессия открывается сразу, как только
    // прочитана она сама, а остальное догоняет по мере получения данных.
    // Раньше экран ждал все источники разом — открытие сессии задерживалось
    // до завершения всех проверок. Частичный сбой — не «данных нет»: каждый
    // непрочитанный источник называется вслух (§4.4), но не блокирует работу.
    const failures: MessageKey[] = [];
    const failed = (key: MessageKey) => {
      if (!failures.includes(key)) failures.push(key);
    };
    const reportFailures = () =>
      setError(failures.length > 0 ? failures.map((key) => t(key)).join(" ") : undefined);

    // 1. Сама сессия — без неё показывать нечего, это единственное ожидание.
    let loadedSession: WorkSession;
    try {
      loadedSession = await getWorkSession(sessionId);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setLoading(false);
      return;
    }
    setCurrent(loadedSession);
    setLoading(false);

    // 2. Работа: диалоги, агенты, результаты, work items — параллельно, каждый
    // источник независим и при сбое называется вслух.
    const [loadedTasks, loadedAgents, loadedArtifacts, loadedWorkItems] = await Promise.all([
      loadAgentTasks().catch(() => {
        failed("sessions.workspace.partialDialogs");
        return [] as AgentTask[];
      }),
      loadAgents().catch(() => [] as Agent[]),
      loadArtifacts().catch(() => {
        failed("sessions.workspace.partialResults");
        return [] as Artifact[];
      }),
      getDesktopClient()
        .invoke<Task[]>("list_tasks")
        .catch(() => {
          failed("sessions.workspace.partialWorkItems");
          return [] as Task[];
        }),
    ]);
    // Локальные черновики диалогов переживают перезагрузку. Раньше серверный
    // список затирал их целиком — и диалог, только что созданный кнопкой
    // «Начать диалог», исчезал сразу после попытки связать его с сессией.
    setAgentTasks((prev) => {
      const drafts = new Set(draftIdsRef.current);
      const serverIds = new Set(loadedTasks.map((task) => task.id));
      const localDrafts = prev.filter((task) => drafts.has(task.id) && !serverIds.has(task.id));
      return [...localDrafts, ...loadedTasks];
    });
    setAgents(loadedAgents);
    setArtifacts(loadedArtifacts);
    setTasks(loadedWorkItems);
    reportFailures();

    // 3. Актуализация (§11): запуски, запросы к человеку, участники и их
    // изменения. Приходит после показа и обновляет сводку «пока вас не было»
    // по мере получения данных, а не задерживает открытие.
    const [loadedRuns, loadedHitl, loadedMembers, loadedMemberChanges] = await Promise.all([
      loadAgentRuns().catch(() => [] as AgentRun[]),
      getDesktopClient()
        .invoke<HITLRequestWithContext[]>("list_hitl_requests")
        .catch(() => [] as HITLRequestWithContext[]),
      listSessionMembers(sessionId).catch(() => [] as SessionMember[]),
      listMemberChanges(sessionId, loadPersonalState(sessionId).lastSeenAt).catch(() => [] as MemberChange[]),
    ]);
    setAgentRuns(loadedRuns);
    setHitlRequests(loadedHitl);
    setMembers(loadedMembers);
    setMemberChanges(loadedMemberChanges);
    setRestoreReady(true);
  }, [sessionId]);

  useEffect(() => {
    void reload();
  }, [reload]);

  // Рабочие копии сессии (§4.2): проверка идёт ОТДЕЛЬНО от восстановления
  // состояния сессии и не задерживает открытие (§4.4). Git читается, ничего
  // не меняется — ни pull, ни fetch.
  useEffect(() => {
    let cancelled = false;
    setCheckoutsChecking(true);
    void (async () => {
      try {
        const checkouts = await listCheckouts().catch(() => []);
        const sessionCheckouts = checkouts.filter((checkout) =>
          (current?.links ?? []).some(
            (link) => link.kind === "checkout" && link.ref_id === checkout.repository_id,
          ),
        );
        const states = await Promise.all(
          sessionCheckouts.map((checkout) => inspectCheckout(checkout.path).catch(() => undefined)),
        );
        if (cancelled) return;
        const found = states.filter((state): state is CheckoutGitState => state !== undefined);
        // §11.3: сбой одной копии не блокирует ни сессию, ни остальные копии,
        // но называется вслух — иначе человек решит, что копия в порядке.
        const failed = sessionCheckouts
          .filter((_, index) => states[index] === undefined)
          .map((checkout) => checkout.path);
        setCheckoutFailures(failed);
        setCheckoutStates(found);
        // Что изменилось с прошлого осмотра (§6.3): ветка, коммит. Снимок
        // сохраняется после показа — в следующий раз сравним с этим.
        const changes: Record<string, CheckoutChange[]> = {};
        for (const state of found) {
          changes[state.path] = detectCheckoutChanges(state, loadCheckoutSnapshot(state.path));
          saveCheckoutSnapshot(state.path, snapshotOf(state));
        }
        setCheckoutChanges(changes);
      } finally {
        if (!cancelled) setCheckoutsChecking(false);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [current, sessionId]);

  // Подробности копии по запросу (§9.2, уровень 3): worktree репозитория и
  // diff. Ни то, ни другое не показывается постоянно.
  const showWorktrees = useCallback(async (path: string) => {
    if (worktrees[path] !== undefined) {
      setWorktrees((prev) => {
        const next = { ...prev };
        delete next[path];
        return next;
      });
      return;
    }
    const list = await listRepoWorktrees(path).catch(() => [] as RepoWorktree[]);
    setWorktrees((prev) => ({ ...prev, [path]: list }));
  }, [worktrees]);

  // Git-активность агентов (§6.4) — по запросу: человек спрашивает, что
  // агент изменил, и получает фактические операции, а не общее «работа
  // идёт». Источник — git.* события журнала, ничего не додумывается.
  // Смысловое обобщение (§8.1): вызывается человеком, не на каждое событие.
  // Модель получает только формальные факты, а её вывод показан отдельно от
  // них и помечен как вывод модели.
  const runSummary = useCallback(async () => {
    if (current === undefined) return;
    setSummaryBusy(true);
    try {
      setSummary(await summarizeWorkSession(current.id));
    } catch (err) {
      setSummary({
        session_id: current.id,
        summary: "",
        assumptions: [],
        facts: [],
        generated_at: new Date().toISOString(),
        error: err instanceof Error ? err.message : String(err),
      });
    } finally {
      setSummaryBusy(false);
    }
  }, [current]);

  // Привязка репозитория и среды к сессии из интерфейса (§2.1, §13 «Сессии»):
  // связь создаётся здесь, а не только через API.
  const linkRepository = useCallback(
    async (repositoryId: string) => {
      try {
        await addWorkSessionLink(sessionId, "repository", repositoryId);
        setLinkingRepository(false);
        await reload();
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      }
    },
    [sessionId, reload],
  );

  const linkEnvironment = useCallback(
    async (targetId: string) => {
      try {
        await addWorkSessionLink(sessionId, "environment", targetId);
        setLinkingEnvironment(false);
        await reload();
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      }
    },
    [sessionId, reload],
  );

  const showRepositoryPicker = useCallback(async () => {
    if (linkingRepository) {
      setLinkingRepository(false);
      return;
    }
    setLinkingRepository(true);
    const projectId = current?.project_id;
    if (projectId === undefined || projectId === "") {
      setRepositories([]);
      return;
    }
    const list = await listProjectRepositories(projectId).catch(() => [] as ProjectRepository[]);
    const linked = new Set((current?.links ?? []).filter((link) => link.kind === "repository").map((link) => link.ref_id));
    setRepositories(list.filter((repository) => !linked.has(repository.id)));
  }, [linkingRepository, current]);

  const showEnvironmentPicker = useCallback(async () => {
    if (linkingEnvironment) {
      setLinkingEnvironment(false);
      return;
    }
    setLinkingEnvironment(true);
    const list = await listTargets().catch(() => [] as ExecutionTarget[]);
    const linked = new Set((current?.links ?? []).filter((link) => link.kind === "environment").map((link) => link.ref_id));
    setAvailableTargets(list.filter((target) => !linked.has(target.id)));
  }, [linkingEnvironment, current]);

  const addMember = useCallback(
    async (userId: string) => {
      if (userId.trim() === "") return;
      try {
        await addSessionMember(sessionId, userId.trim());
        setMembers(await listSessionMembers(sessionId).catch(() => [] as SessionMember[]));
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      }
    },
    [sessionId],
  );

  const removeMember = useCallback(
    async (userId: string) => {
      try {
        await removeSessionMember(sessionId, userId);
        setMembers(await listSessionMembers(sessionId).catch(() => [] as SessionMember[]));
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      }
    },
    [sessionId],
  );

  const showGitActivity = useCallback(async () => {
    if (gitActivityOpen) {
      setGitActivityOpen(false);
      return;
    }
    setGitActivityOpen(true);
    if (gitActivity !== undefined) return;
    try {
      setGitActivity(await sessionGitActivity(sessionId));
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setGitActivity(undefined);
    }
  }, [gitActivityOpen, gitActivity, sessionId]);

  const showDiff = useCallback(async (path: string) => {
    if (openDiff === path) {
      setOpenDiff(undefined);
      setDiff(undefined);
      return;
    }
    setOpenDiff(path);
    setDiffLoading(true);
    try {
      setDiff(await checkoutDiff(path));
    } catch (err) {
      setDiff({ path, staged: false, diff: "", truncated: false, files: [], error: err instanceof Error ? err.message : String(err) });
    } finally {
      setDiffLoading(false);
    }
  }, [openDiff]);

  // Диалоги сессии — те, что связаны с ней (§2.1): одна сессия ведёт несколько
  // линий общения с агентами, и все они видны здесь.
  // Диалоги сессии: серверные связи ПЛЮС локальные черновики, созданные
  // только что. Раньше фильтр шёл строго по связям с сервера, а новый диалог
  // — локальный черновик, которого на сервере ещё нет: он добавлялся в
  // agentTasks, но отфильтровывался обратно, и кнопка «Начать диалог»
  // выглядела нерабочей — список оставался пустым.
  const sessionDialogIds = useMemo(() => (current === undefined ? [] : dialogIdsOf(current)), [current]);
  const sessionDialogs = useMemo(() => {
    const drafts = new Set(draftIds);
    return agentTasks.filter((task) => sessionDialogIds.includes(task.id) || drafts.has(task.id));
  }, [agentTasks, sessionDialogIds, draftIds]);

  // Основной диалог: выбранный человеком (в том числе свежий черновик),
  // иначе первый в сессии.
  const activeDialogId = useMemo(() => {
    if (selectedDialogId !== undefined && sessionDialogs.some((task) => task.id === selectedDialogId)) {
      return selectedDialogId;
    }
    return sessionDialogs[0]?.id;
  }, [selectedDialogId, sessionDialogs]);

  useEffect(() => {
    if (activeDialogId === undefined) return;
    savePersonalState(sessionId, { dialogId: activeDialogId });
  }, [activeDialogId, sessionId]);

  // Сводка сессии (§7.3): компактная смысловая картина того, что происходит без
  // участия человека и что требует участия. Заменила собой прежнюю тихую
  // строку «агент работает в диалогах» — одно состояние не показывается в двух
  // местах (§12.3). Сама сводка собирается ниже, после картины работы.

  // Нажатие на часть сводки открывает подробность именно о ней (§7.3).
  const onDigestPart = useCallback(
    (kind: DigestPartKind) => {
      // То, что идёт в диалоге, и проблема в диалоге ведут прямо в этот диалог:
      // сводка не отправляет человека в общий обзор, когда известно точное
      // место. Если работа идёт фоновым запуском без своего диалога —
      // раскрываем подробности сессии на нужной группе.
      if (kind === "blocked" || kind === "running") {
        const wanted = kind === "blocked" ? ["blocked", "failed"] : ["running", "waiting"];
        const dialog = sessionDialogs.find((item) => wanted.includes((item.status ?? "").toLowerCase()));
        if (dialog !== undefined) {
          setSelectedDialogId(dialog.id);
          return;
        }
      }
      // Открытые вопросы разбираются в единой очереди (§9.2), но если очереди
      // под рукой нет — показываем их в подробностях сессии.
      if (kind === "questions" && onOpenActivity !== undefined) {
        onOpenActivity();
        return;
      }
      const group = DIGEST_GROUP[kind];
      setContextOpen(true);
      setWorkStateFocus(group);
    },
    [sessionDialogs, onOpenActivity],
  );

  // Прокрутка к нужной группе подробностей (§7.3): контекст мог быть свёрнут.
  useEffect(() => {
    if (!contextOpen || workStateFocus === undefined) return;
    const node = globalThis.document?.querySelector(`[data-workstate-group="${workStateFocus}"]`);
    if (node !== null && node !== undefined) {
      (node as HTMLElement).scrollIntoView?.({ block: "nearest" });
    }
  }, [contextOpen, workStateFocus]);

  const projectName =
    current === undefined || current.project_id === undefined || current.project_id === ""
      ? undefined
      : projects.find((project) => project.id === current.project_id)?.name ?? current.project_id;
  const sagaTitle =
    current === undefined || current.saga_id === undefined || current.saga_id === ""
      ? undefined
      : sagas.find((saga) => saga.saga_id === current.saga_id)?.title ?? current.saga_id;
  const view =
    current === undefined
      ? undefined
      : sessionCardView(current, {
          projectName,
          sagaTitle,
        });

  // Связанные work items и результаты (§3.3): доступны, но не занимают
  // основное место — раскрываются по запросу.
  const linkedTaskIds = useMemo(() => (current === undefined ? [] : taskIdsOf(current)), [current]);
  const linkedTasks = useMemo(
    () => tasks.filter((task) => linkedTaskIds.includes(task.id)),
    [tasks, linkedTaskIds],
  );
  const sessionArtifacts = useMemo(() => {
    const ids = new Set(sessionDialogIds);
    return artifacts.filter((artifact) => (artifact.agent_task_id ?? artifact.task_id) !== undefined && ids.has(artifact.agent_task_id ?? artifact.task_id ?? ""));
  }, [artifacts, sessionDialogIds]);

  // Диалоги, которые можно добавить в сессию: ещё не связанные с ней.
  const linkableDialogs = useMemo(
    () => agentTasks.filter((task) => !sessionDialogIds.includes(task.id)),
    [agentTasks, sessionDialogIds],
  );

  const onAddDialog = useCallback(
    async (dialogId: string) => {
      try {
        await addWorkSessionLink(sessionId, "dialog", dialogId);
        setLinkDialogOpen(false);
        setSelectedDialogId(dialogId);
        await reload();
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      }
    },
    [sessionId, reload],
  );

  const onRemoveDialog = useCallback(
    async (dialogId: string) => {
      try {
        await removeWorkSessionLink(sessionId, "dialog", dialogId);
        if (selectedDialogId === dialogId) setSelectedDialogId(undefined);
        await reload();
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      }
    },
    [sessionId, reload, selectedDialogId],
  );

  // Переименование диалога (§7.2): название меняется на месте, без отдельной
  // формы. Локально — сразу, чтобы список не мигал старым именем.
  const onRenameDialog = useCallback((dialogId: string, title: string) => {
    setAgentTasks((prev) => prev.map((task) => (task.id === dialogId ? { ...task, title } : task)));
  }, []);

  // Новый диалог в сессии: черновик живёт до первого сообщения, связь с
  // сессией появляется сразу — диалог принадлежит контексту работы (§2.1).
  const onNewDialog = useCallback(() => {
    const id = `dialog-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`;
    const at = new Date().toISOString();
    setDraftIds((prev) => [id, ...prev]);
    setAgentTasks((prev) => [
      {
        id,
        agent_id: agents[0]?.id ?? "",
        title: t("sessions.workspace.newDialogTitle"),
        status: "idle",
        artifact_ids: [],
        created_at: at,
        updated_at: at,
      },
      ...prev,
    ]);
    setSelectedDialogId(id);
    // Связь с сессией ставится оптимистично: диалог принадлежит контексту
    // работы (§2.1). Локальный черновик сервер пока не знает, поэтому сбой
    // здесь не ошибка пользователя — связь будет создана, когда диалог
    // материализуется после первого сообщения. Раньше эта ошибка всплывала
    // красным баннером сразу после нажатия «Начать диалог».
    void addWorkSessionLink(sessionId, "dialog", id)
      .then(() => reload())
      .catch(() => undefined);
  }, [agents, sessionId, reload, t]);

  const onSelectDialog = useCallback((id: string) => {
    setSelectedDialogId(id);
  }, []);

  // Переименование: применяем к серверу и обновляем сессию локально, чтобы
  // заголовок не мигал старым именем до перезагрузки.
  const startRename = useCallback(() => {
    setRenameValue(current?.title ?? "");
    setRenaming(true);
  }, [current]);

  const cancelRename = useCallback(() => {
    setRenaming(false);
    setRenameValue("");
  }, []);

  const submitRename = useCallback(async () => {
    const title = renameValue.trim();
    if (title === "" || title === current?.title) {
      cancelRename();
      return;
    }
    setRenameBusy(true);
    try {
      const updated = await updateWorkSession({ id: sessionId, title });
      setCurrent(updated);
      setRenaming(false);
      setRenameValue("");
      setError(undefined);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setRenameBusy(false);
    }
  }, [renameValue, current, sessionId, cancelRename]);

  const onToggleRelated = useCallback(() => {
    setRelatedOpen((open) => {
      const next = !open;
      savePersonalState(sessionId, { detailsOpen: next });
      return next;
    });
  }, [sessionId]);

  // Отметка о посещении (§4.1): в следующий раз сводка покажет, что
  // изменилось после этого момента. Сохраняем ПОСЛЕ показа, а не до.
  useEffect(() => {
    if (!restoreReady) return;
    savePersonalState(sessionId, { lastSeenAt: new Date().toISOString() });
  }, [restoreReady, sessionId]);

  // Изменения с последнего посещения (§11.2) — производная от того, что уже
  // пришло: сводка дописывается по мере актуализации (§11.3), а не считается
  // один раз в момент открытия и не задерживает показ сессии.
  const changes = useMemo(() => {
    if (current === undefined) return [];
    return collectSessionChanges({
      session: current,
      lastSeenAt: seenBefore,
      runs: agentRuns,
      tasks,
      hitl: hitlRequests,
      artifacts,
      memberChanges,
      repositoryChanges: Object.entries(checkoutChanges).map(([path, list]) => ({ path, changes: list })),
    });
  }, [current, seenBefore, agentRuns, tasks, hitlRequests, artifacts, memberChanges, checkoutChanges]);

  const changeGroups = useMemo(() => groupSessionChanges(changes), [changes]);

  // Актуальная картина работы (§8): собирается формально из уже загруженных
  // данных — без модели и без дорисовывания пустых разделов.
  const workState = useMemo(() => {
    if (current === undefined) return undefined;
    return buildSessionWorkState({
      session: current,
      runs: agentRuns,
      tasks,
      hitl: hitlRequests,
      artifacts,
      projectName,
      sagaTitle,
    });
  }, [current, agentRuns, tasks, hitlRequests, artifacts, projectName, sagaTitle]);

  // Компактная сводка (§7.3): что идёт само и что требует участия человека.
  const digest = useMemo(
    () =>
      buildSessionDigest({
        state: workState,
        dialogs: sessionDialogs.map((dialog) => ({ id: dialog.id, status: dialog.status })),
        runs: agentRuns.map((run) => ({ run_id: run.run_id, task_id: run.task_id, status: run.status })),
      }),
    [workState, sessionDialogs, agentRuns],
  );

  if (loading) {
    return (
      <div className="screen session-workspace">
        <Spinner label={t("sessions.workspace.loading")} />
      </div>
    );
  }

  // Сессия не найдена (удалили или недоступна): честный отказ вместо пустого
  // рабочего пространства, в котором нечего делать.
  if (current === undefined || view === undefined) {
    return (
      <div className="screen session-workspace">
        <EmptyState
          title={t("sessions.workspace.missingTitle")}
          description={error ?? t("sessions.workspace.missingHint")}
          action={
            <Button variant="secondary" onClick={onBack}>
              {t("sessions.workspace.back")}
            </Button>
          }
        />
      </div>
    );
  }

  return (
    <div className="screen session-workspace">
      <header className="session-workspace__head">
        <Button variant="ghost" size="sm" onClick={onBack}>
          {t("sessions.workspace.back")}
        </Button>
        <div className="session-workspace__title">
          {renaming ? (
            // Ширина инпута повторяет ширину текста: скрытая копия названия
            // задаёт размер, а поле ложится точно по ней. Иначе длинное имя
            // обрезалось бы коротким инпутом, а короткое — растягивалось на
            // всю строку, и заголовок прыгал бы при входе в редактирование.
            <span className="session-workspace__rename-wrap">
              <span className="session-workspace__rename-measure" aria-hidden="true">
                {renameValue}
              </span>
              <input
                className="session-workspace__rename-input"
                value={renameValue}
                autoFocus
                disabled={renameBusy}
                aria-label={t("sessions.workspace.renameLabel")}
                onChange={(event) => setRenameValue(event.target.value)}
                onKeyDown={(event) => {
                  if (event.key === "Enter") {
                    event.preventDefault();
                    void submitRename();
                  }
                  if (event.key === "Escape") {
                    event.preventDefault();
                    cancelRename();
                  }
                }}
                onBlur={() => void submitRename()}
              />
            </span>
          ) : (
            <button
              type="button"
              className="session-workspace__rename"
              title={t("sessions.workspace.renameHint")}
              onClick={startRename}
            >
              <h1>{view.title}</h1>
            </button>
          )}
          {view.context !== undefined && <span className="muted">{view.context}</span>}
        </div>
        <div className="session-workspace__status">
          {/* Состояние работы показано один раз — в сводке ниже (§12.3):
              раньше здесь стояла отдельная строка «агент работает в диалогах»,
              и то же самое дублировалось в подробностях сессии. */}
          <Button
            variant="ghost"
            size="sm"
            aria-expanded={contextOpen}
            onClick={() => setContextOpen((open) => !open)}
          >
            {contextOpen ? t("sessions.workspace.hideContext") : t("sessions.workspace.showContext")}
          </Button>
        </div>
      </header>

      {view.description !== undefined && <p className="session-workspace__subject">{view.description}</p>}
      {view.lastChange !== undefined && (
        <p className="session-workspace__change">
          <span className="muted">{t("sessions.workspace.lastChange")}</span> {view.lastChange}
        </p>
      )}
      {error && <div className="error-banner">{error}</div>}

      {/* §7.3: актуальная картина сессии — компактная смысловая сводка, а не
          набор технических панелей. Отвечает на вопросы «что идёт», «что
          сделано», «что требует меня»; подробности открываются нажатием.
          Стоит сразу под заголовком: человек видит состояние работы, не
          прокручивая ничего. */}
      {hasDigestContent(digest) && <SessionDigestBar digest={digest} onPart={onDigestPart} />}

      {/* Восстановление сессии (§11.2): что изменилось с момента последнего
          посещения. Стоит в основном экране, а не в свёрнутом контексте, —
          иначе человек, вернувшийся после отсутствия, резюме не увидит.
          Показывается ТОЛЬКО когда есть изменения: в обычный рабочий день
          строка не появляется и не мешает диалогу (§7.1). Строится из
          фактического состояния — формальными механизмами, без выдумок модели,
          и дописывается по мере поступления данных (§11.3). */}
      {restoreReady && hasSessionChanges(changes) && (
        <section className="session-workspace__restore">
          <h2>{t("sessions.workspace.sinceLastVisit")}</h2>
          <ul className="session-workspace__items">
            {changeGroups.attention.map((change) => (
              <li key={`${change.kind}-${change.ref_id ?? change.title}`} className="session-workspace__item session-workspace__item--attention">
                <span>{changeLabel(change, t)}</span>
                {change.detail !== undefined && <span className="muted">{change.detail}</span>}
              </li>
            ))}
            {changeGroups.happened.map((change) => (
              <li key={`${change.kind}-${change.ref_id ?? change.title}`} className="session-workspace__item">
                <span>{changeLabel(change, t)}</span>
                {change.detail !== undefined && <span className="muted">{change.detail}</span>}
              </li>
            ))}
          </ul>
        </section>
      )}

      {/* §7.2: диалоги — компактный переключатель, а не длинный ряд чипов над
          рабочим пространством. Внутри: быстрый переход, создание нового,
          переименование и закрытие. Выбранный диалог сохраняется персонально
          (§7.4). */}
      <section className="session-workspace__dialogs">
        <div className="session-workspace__dialogs-bar">
          <span className="muted">{t("sessions.workspace.dialogs")}</span>
          <Button variant="ghost" size="sm" onClick={() => setLinkDialogOpen((open) => !open)}>
            {t("sessions.workspace.linkDialog")}
          </Button>
        </div>
        {linkDialogOpen && (
          <Card className="session-workspace__link">
            {linkableDialogs.length === 0 ? (
              <p className="muted">{t("sessions.workspace.linkDialogEmpty")}</p>
            ) : (
              <ul className="session-workspace__items">
                {linkableDialogs.slice(0, 20).map((dialog) => (
                  <li key={dialog.id} className="session-workspace__item">
                    <button type="button" className="chip chip--link" onClick={() => void onAddDialog(dialog.id)}>
                      {dialog.title}
                    </button>
                  </li>
                ))}
              </ul>
            )}
          </Card>
        )}
        {sessionDialogs.length === 0 ? (
          <EmptyState
            title={t("sessions.workspace.emptyDialogsTitle")}
            description={t("sessions.workspace.emptyDialogsHint")}
            action={
              <Button onClick={onNewDialog}>{t("sessions.workspace.newDialog")}</Button>
            }
          />
        ) : (
          <div className="session-workspace__dialog-pane">
            <DialogSwitcher
              dialogs={sessionDialogs}
              activeDialogId={activeDialogId}
              onSelect={onSelectDialog}
              onCreate={onNewDialog}
              onRename={onRenameDialog}
              onClose={onRemoveDialog}
            />
            <DialogWorkspace
              tasks={sessionDialogs}
              artifacts={artifacts}
              agents={agents}
              draftIds={draftIds}
              selectedTaskId={activeDialogId}
              onSelectTask={onSelectDialog}
              onOpenArtifact={(id) => onOpenArtifact?.(id)}
              onNewDialog={onNewDialog}
              onDraftAgent={(id, agentId) =>
                setAgentTasks((prev) => prev.map((task) => (task.id === id ? { ...task, agent_id: agentId } : task)))
              }
              onDialogDeleted={(id) => {
                setAgentTasks((prev) => prev.filter((task) => task.id !== id));
                setSelectedDialogId((prev) => (prev === id ? undefined : prev));
              }}
              // §7.2 и §17: диалоги сессии уже показаны компактным
              // переключателем выше — второй список рядом с ними дублировал бы
              // навигацию и отнимал место у самого разговора.
              hideThreadList
            />
          </div>
        )}
      </section>

      {/* Контекст сессии — по требованию: участники, сводка с последнего
          посещения, рабочие копии и среды, картина работы, обобщение, связанная
          работа и git-активность. Всё это нужно время от времени, но не должно
          стоять между человеком и диалогом. */}
      {contextOpen && (
        <div className="session-workspace__context">
      {/* Участники сессии (§2.2) и изменения коллег (§4.1): над одной
          сессией работают несколько человек, и это видно. */}
      <section className="session-workspace__members">
        <Button variant="ghost" size="sm" onClick={() => setMembersOpen((open) => !open)} aria-expanded={membersOpen}>
          {membersOpen ? t("sessions.members.hide") : t("sessions.members.show", { count: members.length })}
        </Button>
        {membersOpen && (
          <div className="session-workspace__members-body">
            {members.length === 0 ? (
              <p className="muted">{t("sessions.members.empty")}</p>
            ) : (
              <ul className="session-workspace__items">
                {members.map((member) => (
                  <li key={member.user_id} className="session-workspace__item">
                    <span>{member.name ?? member.user_id}</span>
                    {member.role === "owner" && <Badge tone="info">{t("sessions.members.owner")}</Badge>}
                    <Button variant="ghost" size="sm" onClick={() => void removeMember(member.user_id)}>
                      {t("sessions.members.remove")}
                    </Button>
                  </li>
                ))}
              </ul>
            )}
            <AddMemberForm onAdd={(userId) => void addMember(userId)} />
            {memberChanges.length > 0 && (
              <div className="session-workspace__member-changes">
                <h3>{t("sessions.members.changes")}</h3>
                <ul className="session-workspace__items">
                  {memberChanges.map((change) => (
                    <li key={change.event_id} className="session-workspace__item">
                      <span>{t("sessions.members.change", { actor: change.actor, text: change.text })}</span>
                    </li>
                  ))}
                </ul>
              </div>
            )}
          </div>
        )}
      </section>

      {/* Рабочие копии (§4.2, §4.4): состояние Git читается постепенно и не
          задерживает работу. Ничего не обновляется автоматически. */}
      {(checkoutsChecking || checkoutStates.length > 0 || checkoutFailures.length > 0) && (
        <section className="session-workspace__checkouts">
          <h2>{t("sessions.workspace.checkouts")}</h2>
          {checkoutsChecking && <p className="muted">{t("sessions.workspace.checkoutsChecking")}</p>}
          {/* §11.3: копия, которую не удалось проверить, называется отдельно —
              её сбой не останавливает ни сессию, ни остальные копии. */}
          {checkoutFailures.map((path) => (
            <p key={path} className="muted session-workspace__checkout-failed">
              {t("sessions.workspace.checkoutFailed", { path })}
            </p>
          ))}
          <ul className="session-workspace__items">
            {checkoutStates.map((state) => {
              const view = checkoutStateView(state);
              const changes = checkoutChanges[state.path] ?? [];
              const repoWorktrees = worktrees[state.path];
              const diffOpen = openDiff === state.path;
              return (
                <li key={state.path} className="session-workspace__item session-workspace__item--checkout">
                  <div className="session-workspace__checkout-head">
                    <span className="session-workspace__item-path">{state.path}</span>
                    <Badge tone={view.needsAttention ? "warning" : "neutral"}>{view.summary}</Badge>
                    <span className="muted">{t(view.adviceKey as MessageKey, view.adviceVars)}</span>
                  </div>
                  {/* Что изменилось с прошлого осмотра (§6.3): ветка, коммит. */}
                  {changes.map((change) => (
                    <span key={change.kind} className="session-workspace__item">
                      <Badge tone="info">
                        {t(`sessions.checkout.${change.kind}` as MessageKey, { detail: change.detail ?? "" })}
                      </Badge>
                    </span>
                  ))}
                  {/* Подробности по контекстному действию (§9.2, уровень 3): */}
                  <div className="session-workspace__checkout-actions">
                    <Button variant="ghost" size="sm" onClick={() => void showDiff(state.path)}>
                      {diffOpen ? t("sessions.checkout.hideDiff") : t("sessions.checkout.showDiff")}
                    </Button>
                    <Button variant="ghost" size="sm" onClick={() => void showWorktrees(state.path)}>
                      {repoWorktrees === undefined ? t("sessions.checkout.showWorktrees") : t("sessions.checkout.hideWorktrees")}
                    </Button>
                  </div>
                  {repoWorktrees !== undefined && (
                    <ul className="session-workspace__items">
                      {repoWorktrees.map((worktree) => (
                        <li key={worktree.path} className="session-workspace__item">
                          <span className="session-workspace__item-path">{worktree.path}</span>
                          {worktree.branch !== undefined && <Badge tone="neutral">{worktree.branch}</Badge>}
                          {worktree.main && <Badge tone="info">{t("sessions.checkout.mainWorktree")}</Badge>}
                          {worktree.detached && <Badge tone="warning">{t("sessions.checkout.detached")}</Badge>}
                          {worktree.prunable && <Badge tone="warning">{t("sessions.checkout.prunable")}</Badge>}
                        </li>
                      ))}
                    </ul>
                  )}
                  {diffOpen && (
                    <div className="session-workspace__diff">
                      {diffLoading && <p className="muted">{t("sessions.checkout.diffLoading")}</p>}
                      {!diffLoading && diff?.error !== undefined && (
                        <p className="muted">{t("sessions.checkout.diffError", { error: diff.error })}</p>
                      )}
                      {!diffLoading && diff !== undefined && diff.error === undefined && (
                        <>
                          {diff.files.length === 0 ? (
                            <p className="muted">{t("sessions.checkout.diffEmpty")}</p>
                          ) : (
                            <>
                              <span className="muted">{t("sessions.checkout.diffFiles", { count: diff.files.length })}</span>
                              {diff.truncated && <span className="muted">{t("sessions.checkout.diffTruncated")}</span>}
                              <pre className="session-workspace__diff-text">{diff.diff}</pre>
                            </>
                          )}
                        </>
                      )}
                    </div>
                  )}
                </li>
              );
            })}
          </ul>
        </section>
      )}

      {/* Актуальная картина работы (§8): формальное состояние, а не история
          сообщений. Каждый пункт несёт ссылку на свой источник (§8.1). */}
      {workState !== undefined && hasWorkStateDetails(workState) && (
        <section className="session-workspace__workstate">
          <h2>{t("sessions.workState.title")}</h2>
          <div className="session-workspace__workstate-body">
            <WorkStateGroup
              title={t("sessions.workState.results")}
              items={workState.results}
              groupId="results"
              focused={workStateFocus === "results"}
            />
            <WorkStateGroup
              title={t("sessions.workState.openQuestions")}
              items={workState.openQuestions}
              groupId="openQuestions"
              focused={workStateFocus === "openQuestions"}
            />
            <WorkStateGroup title={t("sessions.workState.decisions")} items={workState.decisions} />
            <WorkStateGroup title={t("sessions.workState.unfinishedWork")} items={workState.unfinishedWork} />
            <WorkStateGroup
              title={t("sessions.workState.activeRuns")}
              items={workState.activeRuns}
              groupId="activeRuns"
              focused={workStateFocus === "activeRuns"}
            />
            <WorkStateGroup
              title={t("sessions.workState.awaitingReview")}
              items={workState.awaitingReview}
              groupId="awaitingReview"
              focused={workStateFocus === "awaitingReview"}
            />
          </div>
        </section>
      )}

      {/* Смысловое обобщение (§8.1): по запросу, вывод модели отдельно от
          фактов, предположения отдельным списком, ссылки на источники. */}
      <section className="session-workspace__summary">
        <Button variant="ghost" size="sm" disabled={summaryBusy} onClick={() => void runSummary()}>
          {summaryBusy ? t("sessions.summary.busy") : t("sessions.summary.run")}
        </Button>
        {summary !== undefined && (
          <div className="session-workspace__summary-body">
            {summary.error !== undefined && summary.error !== "" ? (
              <p className="muted">{t("sessions.summary.error", { error: summary.error })}</p>
            ) : (
              <>
                <div className="session-workspace__summary-text">
                  <Badge tone="info">{t("sessions.summary.model", { model: summary.model ?? "—" })}</Badge>
                  <p>{summary.summary}</p>
                </div>
                {summary.significant !== undefined && summary.significant.length > 0 && (
                  <div className="session-workspace__summary-assumptions">
                    <h3>{t("sessions.summary.significant")}</h3>
                    <ul className="session-workspace__items">
                      {summary.significant.map((item) => (
                        <li key={`${item.ref ?? ""}-${item.text}`} className="session-workspace__item">
                          <span>{item.text}</span>
                          {item.ref !== undefined && item.ref !== "" && (
                            <span className="session-workspace__item-path">[{item.ref}]</span>
                          )}
                        </li>
                      ))}
                    </ul>
                  </div>
                )}
                {summary.problems !== undefined && summary.problems.length > 0 && (
                  <div className="session-workspace__summary-assumptions">
                    <h3>{t("sessions.summary.problems")}</h3>
                    <ul className="session-workspace__items">
                      {summary.problems.map((item) => (
                        <li key={`${item.ref ?? ""}-${item.text}`} className="session-workspace__item">
                          <span>{item.text}</span>
                          {item.ref !== undefined && item.ref !== "" && (
                            <span className="session-workspace__item-path">[{item.ref}]</span>
                          )}
                        </li>
                      ))}
                    </ul>
                  </div>
                )}
                {summary.next_steps !== undefined && summary.next_steps.length > 0 && (
                  <div className="session-workspace__summary-assumptions">
                    <h3>{t("sessions.summary.nextSteps")}</h3>
                    <ul className="session-workspace__items">
                      {summary.next_steps.map((item) => (
                        <li key={`${item.ref ?? ""}-${item.text}`} className="session-workspace__item">
                          <span>{item.text}</span>
                          {item.ref !== undefined && item.ref !== "" && (
                            <span className="session-workspace__item-path">[{item.ref}]</span>
                          )}
                        </li>
                      ))}
                    </ul>
                  </div>
                )}
                {summary.classification !== undefined && summary.classification.length > 0 && (
                  <div className="session-workspace__summary-facts">
                    <h3>{t("sessions.summary.classification")}</h3>
                    <ul className="session-workspace__items">
                      {summary.classification.map((item) => (
                        <li key={`${item.ref}-${item.text}`} className="session-workspace__item">
                          <Badge tone={item.class === "problem" ? "warning" : "neutral"}>
                            {t(`sessions.summary.class_${item.class}` as MessageKey)}
                          </Badge>
                          <span>{item.text}</span>
                        </li>
                      ))}
                    </ul>
                  </div>
                )}
                {summary.assumptions.length > 0 && (
                  <div className="session-workspace__summary-assumptions">
                    <h3>{t("sessions.summary.assumptions")}</h3>
                    <ul className="session-workspace__items">
                      {summary.assumptions.map((assumption) => (
                        <li key={assumption} className="session-workspace__item">
                          <span>{assumption}</span>
                        </li>
                      ))}
                    </ul>
                  </div>
                )}
                {summary.next_step !== undefined && summary.next_step !== "" && (
                  <p className="muted">{t("sessions.summary.nextStep", { step: summary.next_step })}</p>
                )}
              </>
            )}
            {summary.facts.length > 0 && (
              <div className="session-workspace__summary-facts">
                <h3>{t("sessions.summary.facts")}</h3>
                <ul className="session-workspace__items">
                  {summary.facts.map((fact) => (
                    <li key={`${fact.ref}-${fact.text}`} className="session-workspace__item">
                      <span className="session-workspace__item-path">[{fact.ref}]</span>
                      <span>{fact.text}</span>
                    </li>
                  ))}
                </ul>
              </div>
            )}
          </div>
        )}
      </section>

      {/* Репозитории и среды сессии (§2.1, §13): связь создаётся из интерфейса. */}
      <section className="session-workspace__related">
        <Button variant="ghost" size="sm" onClick={() => void showRepositoryPicker()}>
          {linkingRepository ? t("sessions.workspace.linkRepositoryHide") : t("sessions.workspace.linkRepository")}
        </Button>
        <Button variant="ghost" size="sm" onClick={() => void showEnvironmentPicker()}>
          {linkingEnvironment ? t("sessions.workspace.linkEnvironmentHide") : t("sessions.workspace.linkEnvironment")}
        </Button>
        {linkingRepository && (
          repositories.length === 0 ? (
            <p className="muted">{t("sessions.workspace.linkRepositoryEmpty")}</p>
          ) : (
            <ul className="session-workspace__items">
              {repositories.map((repository) => (
                <li key={repository.id} className="session-workspace__item">
                  <button type="button" className="chip chip--link" onClick={() => void linkRepository(repository.id)}>
                    {repository.name}
                  </button>
                </li>
              ))}
            </ul>
          )
        )}
        {linkingEnvironment && (
          availableTargets.length === 0 ? (
            <p className="muted">{t("sessions.workspace.linkEnvironmentEmpty")}</p>
          ) : (
            <ul className="session-workspace__items">
              {availableTargets.map((target) => (
                <li key={target.id} className="session-workspace__item">
                  <button type="button" className="chip chip--link" onClick={() => void linkEnvironment(target.id)}>
                    {target.name}
                  </button>
                </li>
              ))}
            </ul>
          )
        )}
      </section>

      {/* Среды разработки сессии (§7.3): состояние, операции, логи — по запросу. */}
      <SessionEnvironments session={current} project={current?.project_id} />

      {/* Что изменили агенты (§6.4): по запросу, не постоянно (§9.2). */}
      <section className="session-workspace__git">
        <Button variant="ghost" size="sm" onClick={() => void showGitActivity()} aria-expanded={gitActivityOpen}>
          {gitActivityOpen ? t("sessions.gitActivity.hide") : t("sessions.gitActivity.show")}
        </Button>
        {gitActivityOpen && gitActivity !== undefined && (
          <div className="session-workspace__git-body">
            {gitActivity.events.length === 0 ? (
              <p className="muted">{t("sessions.gitActivity.empty")}</p>
            ) : (
              <>
                {gitActivity.commits.length > 0 && (
                  <div className="session-workspace__related-group">
                    <h3>{t("sessions.gitActivity.commits")}</h3>
                    <ul className="session-workspace__items">
                      {gitActivity.commits.map((commit) => (
                        <li key={commit.sha} className="session-workspace__item">
                          <Badge tone="info">{commit.sha}</Badge>
                          {commit.branch !== undefined && <span className="muted">{commit.branch}</span>}
                          {commit.author !== undefined && <span className="muted">{commit.author}</span>}
                        </li>
                      ))}
                    </ul>
                  </div>
                )}
                {gitActivity.branches.length > 0 && (
                  <p className="muted">
                    {t("sessions.gitActivity.branches", { list: gitActivity.branches.join(", ") })}
                  </p>
                )}
                {gitActivity.files.length > 0 && (
                  <p className="muted">{t("sessions.gitActivity.files", { list: gitActivity.files.join(", ") })}</p>
                )}
                {gitActivity.conflicts.length > 0 && (
                  <p className="repo-warning">
                    {t("sessions.gitActivity.conflicts", { count: gitActivity.conflicts.length })}
                  </p>
                )}
                <ul className="session-workspace__items">
                  {gitActivity.events.slice(-10).map((event) => (
                    <li key={event.event_id} className="session-workspace__item">
                      <span>{t("sessions.gitActivity.event", { operation: event.operation, result: event.result })}</span>
                      {event.repository !== undefined && (
                        <span className="session-workspace__item-path">{event.repository}</span>
                      )}
                      {event.branch !== undefined && <Badge tone="neutral">{event.branch}</Badge>}
                    </li>
                  ))}
                </ul>
              </>
            )}
          </div>
        )}
      </section>

      {/* Связанные задачи и результаты (§3.3): доступны по запросу, а не
          занимают основное место рабочего пространства. */}
      <section className="session-workspace__related">
        <Button variant="ghost" size="sm" onClick={onToggleRelated} aria-expanded={relatedOpen}>
          {t("sessions.workspace.related")}
        </Button>
        {relatedOpen && (
          <div className="session-workspace__related-body">
            <div className="session-workspace__related-group">
              <h3>{t("sessions.workspace.workItems")}</h3>
              {linkedTasks.length === 0 ? (
                <p className="muted">{t("sessions.workspace.workItemsEmpty")}</p>
              ) : (
                <ul className="session-workspace__items">
                  {linkedTasks.map((task) => (
                    <li key={task.id} className="session-workspace__item">
                      <span>{task.title}</span>
                      <Badge tone="neutral">{task.status}</Badge>
                    </li>
                  ))}
                </ul>
              )}
            </div>
            <div className="session-workspace__related-group">
              <h3>{t("sessions.workspace.results")}</h3>
              {sessionArtifacts.length === 0 ? (
                <p className="muted">{t("sessions.workspace.resultsEmpty")}</p>
              ) : (
                <ul className="session-workspace__items">
                  {sessionArtifacts.map((artifact) => (
                    <li key={artifact.id} className="session-workspace__item session-workspace__item--result">
                      <div className="session-workspace__checkout-head">
                        <button
                          type="button"
                          className="chip chip--link"
                          onClick={() => onOpenArtifact?.(artifact.id)}
                        >
                          {artifact.title}
                        </button>
                        {artifact.review_state === "pending" && (
                          <Badge tone="info">{t("sessions.apply.awaitingReview")}</Badge>
                        )}
                      </div>
                      {/* Применение результата в рабочую копию (§7.2): явное
                          действие человека, с проверкой совместимости до него. */}
                      {checkoutStates.length > 0 && (
                        <div className="session-workspace__checkout-actions">
                          {checkoutStates.map((state) => (
                            <Button
                              key={state.path}
                              variant="ghost"
                              size="sm"
                              disabled={applyBusy}
                              onClick={() => void prepareApply(artifact.id, state.path)}
                            >
                              {t("sessions.apply.into", { path: state.path })}
                            </Button>
                          ))}
                        </div>
                      )}
                      {applyTarget !== undefined && patchCheck !== undefined && (
                        <div className="session-workspace__apply">
                          {patchCheck.clean ? (
                            <>
                              <span className="muted">
                                {t("sessions.apply.clean", { files: patchCheck.files.join(", ") })}
                              </span>
                              <Button size="sm" disabled={applyBusy} onClick={() => void confirmApply(artifact.id)}>
                                {t("sessions.apply.confirm")}
                              </Button>
                            </>
                          ) : (
                            <span className="repo-warning">
                              {t("sessions.apply.conflict", { reason: patchCheck.reason ?? "—" })}
                            </span>
                          )}
                        </div>
                      )}
                      {applyResult !== undefined && (
                        <span className={applyResult.applied ? "muted" : "repo-warning"}>
                          {applyResult.applied
                            ? t("sessions.apply.done", { files: applyResult.files.join(", ") })
                            : t("sessions.apply.failed", { reason: applyResult.reason ?? "—" })}
                        </span>
                      )}
                    </li>
                  ))}
                </ul>
              )}
            </div>
            <div className="session-workspace__related-group">
              <h3>{t("sessions.workspace.links")}</h3>
              <ul className="session-workspace__items">
                {linksOfKind(current, "repository").map((link) => (
                  <li key={`repo-${link.ref_id}`} className="session-workspace__item">
                    <span className="muted">{t("sessions.workspace.repository")}</span> {link.ref_id}
                  </li>
                ))}
                {linksOfKind(current, "checkout").map((link) => (
                  <li key={`checkout-${link.ref_id}`} className="session-workspace__item">
                    <span className="muted">{t("sessions.workspace.checkout")}</span> {link.ref_id}
                  </li>
                ))}
              </ul>
            </div>
          </div>
        )}
      </section>
        </div>
      )}
    </div>
  );
}
