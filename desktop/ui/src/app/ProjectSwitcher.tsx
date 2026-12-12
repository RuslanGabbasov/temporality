/**
 * Переключатель текущего проекта (§5.5): всегда на виду — проект меняется
 * в течение дня; выбор становится контекстом новых задач и запусков работ
 * агентом (привязка к разговору).
 */

import { useEffect, useRef, useState } from "react";

import type { Project } from "../api/types";
import { cx } from "../design";
import { useLocale } from "../i18n";
import { useActiveProject } from "./activeProject";

export function ProjectSwitcher({ projects }: { projects: Project[] }) {
  const { t } = useLocale();
  const { projectId, setProject } = useActiveProject();
  const [open, setOpen] = useState(false);
  const rootRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    const onDown = (event: MouseEvent) => {
      if (rootRef.current !== null && !rootRef.current.contains(event.target as Node)) {
        setOpen(false);
      }
    };
    document.addEventListener("mousedown", onDown);
    return () => document.removeEventListener("mousedown", onDown);
  }, []);

  const current = projects.find((project) => project.id === projectId);
  const visible = projects.filter((project) => project.archived !== true);

  return (
    <div className="project-switcher" ref={rootRef}>
      <button
        type="button"
        className="project-switcher__button"
        title={t("app.projectSwitcher")}
        aria-haspopup="listbox"
        aria-expanded={open}
        onClick={() => setOpen((value) => !value)}
      >
        <span className="project-switcher__dot" aria-hidden="true" />
        <span className="project-switcher__name">{current?.name ?? t("app.noProject")}</span>
        <span className="project-switcher__chevron" aria-hidden="true">▾</span>
      </button>
      {open && (
        <ul className="project-switcher__menu" role="listbox" aria-label={t("app.projectSwitcher")}>
          <li>
            <button
              type="button"
              className={cx("project-switcher__option", projectId === undefined && "project-switcher__option--active")}
              onClick={() => {
                setProject(undefined);
                setOpen(false);
              }}
            >
              {t("app.noProject")}
            </button>
          </li>
          {visible.map((project) => (
            <li key={project.id}>
              <button
                type="button"
                className={cx("project-switcher__option", projectId === project.id && "project-switcher__option--active")}
                onClick={() => {
                  setProject(project.id);
                  setOpen(false);
                }}
              >
                {project.name}
              </button>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
