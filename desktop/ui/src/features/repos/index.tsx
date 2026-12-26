/**
 * «Репозитории» (§20) — разводящая страница десктоп-клиента для разработчика.
 *
 * Разработчик за своей машиной мыслит репозиториями, эпиками (сагами) и
 * тикетами, а не «проектами и задачами менеджера». Отсюда и устроена страница:
 * слева — его репозитории (папки на его диске), справа — выбранный
 * репозиторий: связанный проект, его эпики и открытые тикеты, и действия
 * «работать в этой папке» (черновик диалога с `@folder:`) и «новый тикет».
 *
 * Связь «папка ↔ репозиторий ↔ проект» живёт в конфиге приложения (сервер
 * диска разработчика не видит); эпики и тикеты приходят с сервера по
 * связанному проекту.
 */

import { useCallback, useEffect, useMemo, useState } from "react";

import { getDesktopClient } from "../../api/client";
import type { Project, Repository, RepositoryProbe, SagaBrief, Task } from "../../api/types";
import { Badge, Button, Card, EmptyState, Input, Select, Spinner } from "../../design";
import type { MessageKey } from "../../i18n";
import { useLocale } from "../../i18n";
import { useActiveProject } from "../../app/activeProject";
import { requestComposerDraft } from "../agents/navigation";
import {
  addRepository,
  linkRepository,
  listRepositories,
  listSagas,
  probeFolder,
  removeRepository,
} from "./api";
import {
  displayPath,
  folderMention,
  openTickets,
  projectOfRepository,
  repoHealth,
  repoTitle,
  sagaTitle,
  sagasOfRepository,
  sortRepositories,
  summarizeProbe,
  ticketsOfRepository,
  validateFolderPath,
} from "./reposModel";
import "./repos.css";

export interface ReposScreenProps {
  /** Переход в раздел «Агенты» после подготовки черновика с `@folder:`. */
  onOpenAgents?: () => void;
  /** Переход к списку тикетов (доска эпиков и тикетов). */
  onOpenBoards?: () => void;
  projects: Project[];
  tasks: Task[];
  home?: string;
}

export function ReposScreen({ onOpenAgents, onOpenBoards, projects, tasks, home }: ReposScreenProps) {
  const { t } = useLocale();
  const { setProject: setActiveProject } = useActiveProject();
  const [repositories, setRepositories] = useState<Repository[]>([]);
  const [selectedId, setSelectedId] = useState<string | undefined>();
  const [sagas, setSagas] = useState<SagaBrief[]>([]);
  const [sagasError, setSagasError] = useState<string | undefined>();
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | undefined>();
  const [adding, setAdding] = useState(false);
  const [draftPath, setDraftPath] = useState("");
  const [draftProject, setDraftProject] = useState("");
  const [probe, setProbe] = useState<RepositoryProbe | null>(null);
  const [busy, setBusy] = useState(false);

  const reload = useCallback(async () => {
    try {
      const loaded = await listRepositories();
      setRepositories(sortRepositories(loaded));
      setSelectedId((prev) => prev ?? loaded[0]?.id);
      setError(undefined);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void reload();
  }, [reload]);

  const selected = useMemo(
    () => repositories.find((repository) => repository.id === selectedId) ?? repositories[0],
    [repositories, selectedId],
  );

  // Эпики приходят с сервера по связанному проекту: без проекта запроса нет.
  useEffect(() => {
    const projectId = selected?.project_id;
    if (projectId === undefined || projectId === "") {
      setSagas([]);
      setSagasError(undefined);
      return;
    }
    let cancelled = false;
    setSagasError(undefined);
    void listSagas(projectId)
      .then((loaded) => {
        if (!cancelled) setSagas(loaded);
      })
      .catch((err: unknown) => {
        if (!cancelled) {
          setSagas([]);
          setSagasError(err instanceof Error ? err.message : String(err));
        }
      });
    return () => {
      cancelled = true;
    };
  }, [selected?.project_id]);

  const repositoryTickets = useMemo(
    () => (selected === undefined ? [] : openTickets(ticketsOfRepository(selected, tasks))),
    [selected, tasks],
  );
  const repositorySagas = useMemo(
    () => (selected === undefined ? [] : sagasOfRepository(selected, sagas)),
    [selected, sagas],
  );

  const onProbe = useCallback(async () => {
    const validation = validateFolderPath(draftPath);
    if (!validation.ok) {
      setError(t((validation.messageKey ?? "repo.add.pathRequired") as MessageKey));
      return;
    }
    try {
      setProbe(await probeFolder(draftPath));
      setError(undefined);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }, [draftPath, t]);

  const onAdd = useCallback(async () => {
    setBusy(true);
    try {
      const added = await addRepository(draftPath, draftProject);
      await reload();
      setSelectedId(added.id);
      setAdding(false);
      setDraftPath("");
      setDraftProject("");
      setProbe(null);
      setError(undefined);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }, [draftPath, draftProject, reload]);

  const onLink = useCallback(
    async (repository: Repository, projectId: string) => {
      try {
        const updated = await linkRepository(repository.id, projectId);
        setRepositories((prev) => sortRepositories(prev.map((item) => (item.id === updated.id ? updated : item))));
        setError(undefined);
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      }
    },
    [],
  );

  const onRemove = useCallback(
    async (repository: Repository) => {
      try {
        await removeRepository(repository.id);
        setRepositories((prev) => prev.filter((item) => item.id !== repository.id));
        setSelectedId((prev) => (prev === repository.id ? undefined : prev));
        setError(undefined);
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      }
    },
    [],
  );

  // «Работать в этой папке»: черновик диалога с `@folder:<путь>` — та же
  // рабочая папка, что понимают ядро и ран (§20 + docs/chat-mentions.md).
  const workHere = useCallback(
    (repository: Repository) => {
      if (repository.project_id !== undefined && repository.project_id !== "") {
        setActiveProject(repository.project_id);
      }
      requestComposerDraft(folderMention(repository));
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
          <div className="repo-add__row">
            <Input
              value={draftPath}
              onValueChange={setDraftPath}
              placeholder={t("repo.add.pathPlaceholder")}
              aria-label={t("repo.add.pathLabel")}
            />
            <Button variant="secondary" onClick={() => void onProbe()}>
              {t("repo.add.check")}
            </Button>
          </div>
          {probe !== null && (
            <p className="repo-add__probe">
              {(() => {
                const summary = summarizeProbe(probe);
                const details = [
                  summary.name,
                  summary.isGit ? t("repo.probe.isGit", { branch: summary.branch ?? "—" }) : t("repo.probe.notGit"),
                ];
                return (
                  <>
                    <Badge tone={summary.usable ? "success" : "danger"}>{details[0]}</Badge>{" "}
                    <span className="muted">{details[1]}</span>
                    {summary.warningKey !== undefined && (
                      <span className="repo-warning"> {t(summary.warningKey as MessageKey)}</span>
                    )}
                  </>
                );
              })()}
            </p>
          )}
          <div className="repo-add__row">
            <Select
              value={draftProject}
              onValueChange={setDraftProject}
              label={t("repo.add.projectLabel")}
              options={[
                { value: "", label: t("repo.add.noProject") },
                ...projects.map((project) => ({ value: project.id, label: project.name })),
              ]}
            />
            <Button onClick={() => void onAdd()} disabled={busy}>
              {t("repo.add.submit")}
            </Button>
          </div>
          <p className="muted">{t("repo.add.hint")}</p>
        </Card>
      )}

      {repositories.length === 0 ? (
        <EmptyState title={t("repo.emptyTitle")} description={t("repo.emptyHint")} />
      ) : (
        <div className="repos-split">
          <aside className="repos-list">
            {repositories.map((repository) => {
              const health = repoHealth(repository);
              const project = projectOfRepository(repository, projects);
              const ticketCount = openTickets(ticketsOfRepository(repository, tasks)).length;
              return (
                <Card
                  key={repository.id}
                  className={`repo-card${repository.id === selected?.id ? " repo-card--selected" : ""}`}
                  selected={repository.id === selected?.id}
                  onClick={() => setSelectedId(repository.id)}
                  title={repoTitle(repository)}
                  subtitle={<span className="muted repo-card__path">{displayPath(repository.path, home)}</span>}
                >
                  <span className="chip-row">
                    {project !== undefined && <Badge tone="info">{project.name}</Badge>}
                    {repository.branch !== undefined && <Badge tone="neutral">{repository.branch}</Badge>}
                    <Badge tone={health.health === "ok" ? "success" : "warning"}>{t(health.messageKey as MessageKey)}</Badge>
                    {ticketCount > 0 && <Badge tone="accent">{t("repo.ticketsCount", { count: ticketCount })}</Badge>}
                  </span>
                </Card>
              );
            })}
          </aside>

          {selected !== undefined && (
            <section className="repo-detail">
              <header className="repo-detail__head">
                <div>
                  <h2>{repoTitle(selected)}</h2>
                  <p className="muted">{displayPath(selected.path, home)}</p>
                </div>
                <div className="repo-detail__actions">
                  <Button onClick={() => workHere(selected)}>{t("repo.workHere")}</Button>
                  {onOpenBoards !== undefined && (
                    <Button variant="secondary" onClick={onOpenBoards}>
                      {t("repo.openBoards")}
                    </Button>
                  )}
                  <Button variant="ghost" onClick={() => void onRemove(selected)}>
                    {t("repo.remove")}
                  </Button>
                </div>
              </header>

              <RepoHealthNote repository={selected} />

              <div className="repo-detail__link">
                <Select
                  value={selected.project_id ?? ""}
                  onValueChange={(value: string) => void onLink(selected, value)}
                  label={t("repo.linkedProject")}
                  options={[
                    { value: "", label: t("repo.add.noProject") },
                    ...projects.map((project) => ({ value: project.id, label: project.name })),
                  ]}
                />
              </div>

              {selected.project_id === undefined || selected.project_id === "" ? (
                <EmptyState compact title={t("repo.noProjectTitle")} description={t("repo.noProjectHint")} />
              ) : (
                <div className="repo-detail__columns">
                  <div className="repo-column">
                    <h3>{t("repo.epics")}</h3>
                    {sagasError !== undefined && <p className="repo-warning">{t("repo.epicsError", { error: sagasError })}</p>}
                    {repositorySagas.length === 0 ? (
                      <p className="muted">{t("repo.epicsEmpty")}</p>
                    ) : (
                      <ul className="repo-items">
                        {repositorySagas.map((saga) => (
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
                    {repositoryTickets.length === 0 ? (
                      <p className="muted">{t("repo.ticketsEmpty")}</p>
                    ) : (
                      <ul className="repo-items">
                        {repositoryTickets.map((task) => (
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
              )}

              <p className="muted repo-detail__note">{t("repo.folderNote", { folder: folderMention(selected).trim() })}</p>
            </section>
          )}
        </div>
      )}
    </div>
  );
}

/** Честное состояние папки: то, из-за чего «агент не может тут работать». */
function RepoHealthNote({ repository }: { repository: Repository }) {
  const { t } = useLocale();
  const health = repoHealth(repository);
  if (health.health === "ok") return null;
  return <p className="repo-warning">{t(health.messageKey as MessageKey)}</p>;
}

/** Домашний каталог машины: пути показываются как `~/Projects/foo` — так же,
 *  как их пишет сам разработчик и понимает `@folder:`. Без Tauri (mock, тесты)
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
