/**
 * «Репозитории» (§20) — разводящая страница десктоп-клиента для разработчика.
 *
 * Разработчик за своей машиной мыслит репозиториями, эпиками (сагами) и
 * тикетами, а не «проектами и задачами менеджера». Отсюда и устройство
 * страницы: сверху — ПРОЕКТЫ, внутри проекта — его ОБЩИЕ репозитории (у
 * проекта их несколько, каноническая запись живёт на сервере) с состоянием
 * ЛОКАЛЬНОЙ копии на этой машине, и одни на проект эпики и открытые тикеты.
 *
 * Общее и личное разведены честно: репозиторий, эпики и тикеты приходят с
 * сервера и одинаковы у всей команды; путь копии, её ветка и разрешение
 * локального исполнения — свойства этой машины.
 */

import { useCallback, useEffect, useMemo, useState } from "react";

import { getDesktopClient } from "../../api/client";
import type {
  Project,
  ProjectRepository,
  RepositoryCheckout,
  RepositoryProbe,
  SagaBrief,
  Task,
} from "../../api/types";
import { Badge, Button, Card, EmptyState, Input, Select, Spinner } from "../../design";
import type { MessageKey } from "../../i18n";
import { useLocale } from "../../i18n";
import { useActiveProject } from "../../app/activeProject";
import { requestComposerDraft } from "../agents/navigation";
import { consumeRepositoryJump, onRepositoryJump } from "./navigation";
import {
  createProjectRepository,
  deleteProjectRepository,
  listCheckouts,
  listProjectRepositories,
  listSagas,
  probeFolder,
  removeCheckout,
  setCheckout,
} from "./api";
import {
  checkoutHealth,
  checkoutsOf,
  displayPath,
  folderMention,
  groupByProject,
  openTickets,
  orphanedCheckouts,
  remoteMismatch,
  repositoryTitle,
  sagaTitle,
  summarizeProbe,
  ticketsOfProject,
  validateFolderPath,
} from "./reposModel";
import "./repos.css";

export interface ReposScreenProps {
  /** Переход в раздел «Агенты» после подготовки черновика с `@folder:`. */
  onOpenAgents?: () => void;
  /** Переход к доске эпиков и тикетов. */
  onOpenBoards?: () => void;
  projects: Project[];
  tasks: Task[];
  home?: string;
}

/** Состояние формы «завести общий репозиторий проекта». */
interface NewRepositoryDraft {
  projectId: string;
  name: string;
  remoteUrl: string;
  defaultBranch: string;
}

const emptyNewRepository: NewRepositoryDraft = {
  projectId: "",
  name: "",
  remoteUrl: "",
  defaultBranch: "",
};

export function ReposScreen({ onOpenAgents, onOpenBoards, projects, tasks, home }: ReposScreenProps) {
  const { t } = useLocale();
  const { setProject: setActiveProject } = useActiveProject();
  const [repositories, setRepositories] = useState<ProjectRepository[]>([]);
  const [checkouts, setCheckouts] = useState<RepositoryCheckout[]>([]);
  const [sagasByProject, setSagasByProject] = useState<Record<string, SagaBrief[]>>({});
  const [sagasError, setSagasError] = useState<string | undefined>();
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | undefined>();
  const [adding, setAdding] = useState(false);
  const [draft, setDraft] = useState<NewRepositoryDraft>(emptyNewRepository);
  // Привязка локальной копии: какой репозиторий и что нашли в папке.
  const [linkingId, setLinkingId] = useState<string | undefined>();
  const [linkPath, setLinkPath] = useState("");
  const [linkProbe, setLinkProbe] = useState<RepositoryProbe | null>(null);
  const [busy, setBusy] = useState(false);
  // Репозиторий, к которому привела командная палитра (§13): карточка
  // подсвечивается и прокручивается, а не теряется в общем списке.
  const [focusedRepoId, setFocusedRepoId] = useState<string | undefined>();

  useEffect(() => {
    const pending = consumeRepositoryJump();
    if (pending !== undefined) setFocusedRepoId(pending.repositoryId);
    return onRepositoryJump((jump) => setFocusedRepoId(jump.repositoryId));
  }, []);

  // Общие репозитории грузятся по проектам: сервер отдаёт их по одному
  // проекту, и это же даёт честную картину «у проекта N репозиториев».
  const reload = useCallback(async () => {
    try {
      const [local, perProject] = await Promise.all([
        listCheckouts(),
        Promise.all(projects.map((project) => listProjectRepositories(project.id).catch(() => []))),
      ]);
      setCheckouts(local);
      setRepositories(perProject.flat());
      setError(undefined);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, [projects]);

  useEffect(() => {
    void reload();
  }, [reload]);

  const groups = useMemo(() => groupByProject(repositories, projects), [repositories, projects]);

  // Прокрутка к найденному репозиторию (§13): экран мог быть смонтирован
  // позже перехода, поэтому ждём, пока карточка появится в разметке.
  useEffect(() => {
    if (focusedRepoId === undefined || loading) return;
    const node = globalThis.document?.querySelector(`[data-repository-id="${focusedRepoId}"]`);
    if (node !== null && node !== undefined) {
      (node as HTMLElement).scrollIntoView?.({ block: "center" });
    }
  }, [focusedRepoId, loading, repositories]);

  // Эпики — свойство проекта, поэтому грузим один раз на группу.
  useEffect(() => {
    let cancelled = false;
    const missing = groups.map((group) => group.projectId).filter((id) => sagasByProject[id] === undefined);
    if (missing.length === 0) return;
    void Promise.all(
      missing.map((projectId) =>
        listSagas(projectId)
          .then((sagas) => [projectId, sagas] as const)
          .catch((err: unknown) => {
            if (!cancelled) setSagasError(err instanceof Error ? err.message : String(err));
            return [projectId, [] as SagaBrief[]] as const;
          }),
      ),
    ).then((entries) => {
      if (cancelled) return;
      setSagasByProject((prev) => {
        const next = { ...prev };
        for (const [projectId, sagas] of entries) next[projectId] = sagas;
        return next;
      });
    });
    return () => {
      cancelled = true;
    };
  }, [groups, sagasByProject]);

  const orphaned = useMemo(() => orphanedCheckouts(checkouts, repositories), [checkouts, repositories]);

  const onCreate = useCallback(async () => {
    const projectId = draft.projectId !== "" ? draft.projectId : projects[0]?.id ?? "";
    if (projectId === "") {
      setError(t("repo.add.projectRequired"));
      return;
    }
    if (draft.name.trim() === "" && draft.remoteUrl.trim() === "") {
      setError(t("repo.add.nameRequired"));
      return;
    }
    setBusy(true);
    try {
      await createProjectRepository({
        projectId,
        name: draft.name.trim(),
        remoteUrl: draft.remoteUrl.trim(),
        defaultBranch: draft.defaultBranch.trim(),
      });
      setDraft(emptyNewRepository);
      setAdding(false);
      setError(undefined);
      await reload();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }, [draft, projects, reload, t]);

  const onDelete = useCallback(
    async (repository: ProjectRepository) => {
      setBusy(true);
      try {
        await deleteProjectRepository(repository.id);
        setError(undefined);
        await reload();
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      } finally {
        setBusy(false);
      }
    },
    [reload],
  );

  const startLinking = useCallback((repository: ProjectRepository, current?: RepositoryCheckout) => {
    setLinkingId(repository.id);
    setLinkPath(current?.path ?? "");
    setLinkProbe(null);
    setError(undefined);
  }, []);

  const onProbe = useCallback(
    async (repository: ProjectRepository) => {
      const validation = validateFolderPath(linkPath);
      if (!validation.ok) {
        setError(t((validation.messageKey ?? "repo.add.pathRequired") as MessageKey));
        return;
      }
      try {
        const found = await probeFolder(linkPath);
        setLinkProbe(found);
        // Папка с чужим remote — скорее всего, не тот репозиторий: говорим
        // об этом до привязки, а не после первого же странного поведения.
        setError(
          remoteMismatch(repository, found) ? t("repo.probe.remoteMismatch") : undefined,
        );
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      }
    },
    [linkPath, t],
  );

  const onLink = useCallback(async () => {
    if (linkingId === undefined) return;
    setBusy(true);
    try {
      await setCheckout(linkingId, linkPath);
      setLinkingId(undefined);
      setLinkPath("");
      setLinkProbe(null);
      setError(undefined);
      await reload();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }, [linkingId, linkPath, reload]);

  const onForgetCopy = useCallback(
    async (checkout: RepositoryCheckout) => {
      setBusy(true);
      try {
        // Копия опознаётся ПУТЁМ (§6.2: у репозитория может быть несколько
        // worktree) — удаляется именно она, а не все копии репозитория.
        await removeCheckout(checkout.path);
        setError(undefined);
        await reload();
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      } finally {
        setBusy(false);
      }
    },
    [reload],
  );

  // «Работать в этой папке»: черновик диалога с `@folder:<путь копии>` — та же
  // рабочая папка, что понимают ядро и ран (docs/chat-mentions.md).
  const workHere = useCallback(
    (repository: ProjectRepository, checkout: RepositoryCheckout) => {
      setActiveProject(repository.project_id);
      requestComposerDraft(folderMention(checkout));
      onOpenAgents?.();
    },
    [onOpenAgents, setActiveProject],
  );

  if (loading) {
    return (
      <div className="screen repos-screen">
        <Spinner label={t("repo.loading")} />
      </div>
    );
  }

  return (
    <div className="screen repos-screen">
      <div className="repos-screen__bar">
        <h1>{t("nav.repos")}</h1>
        <Button variant="secondary" onClick={() => setAdding((open) => !open)}>
          {t("repo.add.open")}
        </Button>
      </div>
      {error && <div className="error-banner">{error}</div>}

      {adding && (
        <Card className="repo-add">
          <p className="muted">{t("repo.add.hint")}</p>
          <div className="repo-add__row">
            <Select
              value={draft.projectId}
              onValueChange={(value: string) => setDraft((prev) => ({ ...prev, projectId: value }))}
              label={t("repo.add.projectLabel")}
              options={projects.map((project) => ({ value: project.id, label: project.name }))}
            />
            <Input
              value={draft.name}
              onValueChange={(value: string) => setDraft((prev) => ({ ...prev, name: value }))}
              placeholder={t("repo.add.namePlaceholder")}
              aria-label={t("repo.add.nameLabel")}
            />
          </div>
          <div className="repo-add__row">
            <Input
              value={draft.remoteUrl}
              onValueChange={(value: string) => setDraft((prev) => ({ ...prev, remoteUrl: value }))}
              placeholder={t("repo.add.remotePlaceholder")}
              aria-label={t("repo.add.remoteLabel")}
            />
            <Input
              value={draft.defaultBranch}
              onValueChange={(value: string) => setDraft((prev) => ({ ...prev, defaultBranch: value }))}
              placeholder={t("repo.add.branchPlaceholder")}
              aria-label={t("repo.add.branchLabel")}
            />
            <Button onClick={() => void onCreate()} disabled={busy}>
              {t("repo.add.submit")}
            </Button>
          </div>
        </Card>
      )}

      {groups.length === 0 && orphaned.length === 0 ? (
        <EmptyState title={t("repo.emptyTitle")} description={t("repo.emptyHint")} />
      ) : (
        <div className="repo-groups">
          {groups.map((group) => {
            const projectName = group.project?.name ?? group.projectId;
            const projectSagas = sagasByProject[group.projectId] ?? [];
            const projectTickets = openTickets(ticketsOfProject(group.projectId, tasks));
            return (
              <section key={group.projectId} className="repo-group">
                <header className="repo-group__head">
                  <h2>{projectName}</h2>
                  <span className="muted">{t("repo.repositoriesCount", { count: group.repositories.length })}</span>
                  {onOpenBoards !== undefined && (
                    <Button variant="ghost" onClick={onOpenBoards}>
                      {t("repo.openBoards")}
                    </Button>
                  )}
                </header>

                <div className="repo-group__columns">
                  <div className="repo-column">
                    <h3>{t("repo.repositories")}</h3>
                    {group.repositories.map((repository) => {
                      const repositoryCheckouts = checkoutsOf(repository, checkouts);
                      const checkout = repositoryCheckouts[0];
                      const health = checkoutHealth(checkout);
                      const linking = linkingId === repository.id;
                      return (
                        <Card
                          key={repository.id}
                          className={
                            focusedRepoId === repository.id ? "repo-card repo-card--focused" : "repo-card"
                          }
                          data-repository-id={repository.id}
                          title={repositoryTitle(repository)}
                        >
                          <div className="repo-card__meta">
                            {repository.remote_url !== undefined && repository.remote_url !== "" && (
                              <span className="muted repo-card__path">{repository.remote_url}</span>
                            )}
                            {repository.default_branch !== undefined && repository.default_branch !== "" && (
                              <Badge tone="neutral">{repository.default_branch}</Badge>
                            )}
                          </div>

                          <div className="repo-card__copy">
                            <span className="muted">{t("repo.localCopy")}</span>
                            {/* У репозитория может быть несколько рабочих копий
                                (worktree, §6.2) — показываем каждую, а не первую. */}
                            {repositoryCheckouts.length === 0 ? (
                              <Badge tone="warning">{t("repo.health.noCopy")}</Badge>
                            ) : (
                              repositoryCheckouts.map((copy) => {
                                const copyHealth = checkoutHealth(copy);
                                return (
                                  <span key={copy.path} className="repo-card__copy-item">
                                    <span className="repo-card__path">{displayPath(copy.path, home)}</span>
                                    {copy.branch !== undefined && <Badge tone="neutral">{copy.branch}</Badge>}
                                    <Badge tone={copyHealth.health === "ok" ? "success" : "warning"}>
                                      {t(copyHealth.messageKey as MessageKey)}
                                    </Badge>
                                    <Button variant="ghost" size="sm" onClick={() => void onForgetCopy(copy)} disabled={busy}>
                                      {t("repo.forgetCopy")}
                                    </Button>
                                  </span>
                                );
                              })
                            )}
                          </div>

                          <div className="repo-card__actions">
                            {checkout !== undefined && health.health !== "missing" && (
                              <Button onClick={() => workHere(repository, checkout)}>{t("repo.workHere")}</Button>
                            )}
                            <Button variant="secondary" onClick={() => startLinking(repository, checkout)}>
                              {checkout === undefined ? t("repo.linkCopy") : t("repo.changeCopy")}
                            </Button>
                            <Button variant="ghost" onClick={() => void onDelete(repository)} disabled={busy}>
                              {t("repo.remove")}
                            </Button>
                          </div>

                          {linking && (
                            <div className="repo-link">
                              <div className="repo-add__row">
                                <Input
                                  value={linkPath}
                                  onValueChange={setLinkPath}
                                  placeholder={t("repo.add.pathPlaceholder")}
                                  aria-label={t("repo.add.pathLabel")}
                                />
                                <Button variant="secondary" onClick={() => void onProbe(repository)}>
                                  {t("repo.add.check")}
                                </Button>
                                <Button onClick={() => void onLink()} disabled={busy}>
                                  {t("repo.linkSubmit")}
                                </Button>
                              </div>
                              {linkProbe !== null && (
                                <p className="repo-add__probe">
                                  {(() => {
                                    const summary = summarizeProbe(linkProbe);
                                    return (
                                      <>
                                        <Badge tone={summary.usable ? "success" : "danger"}>{summary.name}</Badge>{" "}
                                        <span className="muted">
                                          {summary.isGit
                                            ? t("repo.probe.isGit", { branch: summary.branch ?? "—" })
                                            : t("repo.probe.notGit")}
                                        </span>
                                        {summary.warningKey !== undefined && (
                                          <span className="repo-warning"> {t(summary.warningKey as MessageKey)}</span>
                                        )}
                                      </>
                                    );
                                  })()}
                                </p>
                              )}
                            </div>
                          )}
                        </Card>
                      );
                    })}
                  </div>

                  <div className="repo-column">
                    <h3>{t("repo.epics")}</h3>
                    {sagasError !== undefined && (
                      <p className="repo-warning">{t("repo.epicsError", { error: sagasError })}</p>
                    )}
                    {projectSagas.length === 0 ? (
                      <p className="muted">{t("repo.epicsEmpty")}</p>
                    ) : (
                      <ul className="repo-items">
                        {projectSagas.map((saga) => (
                          <li key={saga.saga_id} className="repo-item">
                            <span className="repo-item__title">{sagaTitle(saga)}</span>
                            {saga.running !== undefined && saga.running > 0 && (
                              <Badge tone="info">{t("repo.epicRunning", { count: saga.running })}</Badge>
                            )}
                            {saga.goal !== undefined && saga.goal !== "" && (
                              <span className="muted repo-item__sub">{saga.goal}</span>
                            )}
                          </li>
                        ))}
                      </ul>
                    )}
                  </div>

                  <div className="repo-column">
                    <h3>{t("repo.tickets")}</h3>
                    {projectTickets.length === 0 ? (
                      <p className="muted">{t("repo.ticketsEmpty")}</p>
                    ) : (
                      <ul className="repo-items">
                        {projectTickets.map((task) => (
                          <li key={task.id} className="repo-item">
                            <span className="repo-item__title">{task.title}</span>
                            <Badge tone="neutral">{task.status}</Badge>
                            {task.due_at !== undefined && (
                              <span className="muted repo-item__sub">{task.due_at.slice(0, 10)}</span>
                            )}
                          </li>
                        ))}
                      </ul>
                    )}
                  </div>
                </div>
              </section>
            );
          })}

          {orphaned.length > 0 && (
            <section className="repo-group">
              <header className="repo-group__head">
                <h2>{t("repo.orphaned")}</h2>
              </header>
              <p className="muted">{t("repo.orphanedHint")}</p>
              <ul className="repo-items">
                {orphaned.map((checkout) => (
                  <li key={checkout.path} className="repo-item">
                    <span className="repo-card__path">{displayPath(checkout.path, home)}</span>
                    <Button variant="ghost" onClick={() => void removeCheckout(checkout.path).then(reload)}>
                      {t("repo.forgetCopy")}
                    </Button>
                  </li>
                ))}
              </ul>
            </section>
          )}
        </div>
      )}
    </div>
  );
}

/** Домашний каталог машины: пути показываются как `~/Projects/foo` — так же,
 *  как их пишет разработчик и понимает `@folder:`. Без Tauri (mock, тесты)
 *  каталога нет, и пути показываются полностью — это честный фоллбэк. */
export function useHomeDir(): string | undefined {
  const [home, setHome] = useState<string | undefined>();
  useEffect(() => {
    let cancelled = false;
    void getDesktopClient()
      .invoke<string | null>("get_home_dir")
      .then((value) => {
        if (!cancelled && typeof value === "string" && value !== "") setHome(value);
      })
      .catch(() => undefined);
    return () => {
      cancelled = true;
    };
  }, []);
  return home;
}
