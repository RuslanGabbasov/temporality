/**
 * Проект артефакта по его задаче: артефакт не несёт project_id, но картинки в
 * его теле (/workspace/…) читаются из рабочего пространства проекта (§7.4).
 * Связь — task_id (или agent_task_id делегированного рана) → Task.project_id.
 */

import { useEffect, useState } from "react";

import { getDesktopClient } from "../../api/client";
import type { Artifact, Task } from "../../api/types";

export function useArtifactProject(artifact: Artifact | null): string | undefined {
  const taskId = artifact?.task_id;
  const agentTaskId = artifact?.agent_task_id;
  const [project, setProject] = useState<string | undefined>(undefined);

  useEffect(() => {
    if (taskId === undefined && agentTaskId === undefined) return;
    let cancelled = false;
    void getDesktopClient()
      .invoke<Task[]>("list_tasks")
      .then((tasks) => {
        if (cancelled) return;
        const task = (tasks ?? []).find(
          (item) => item.id === taskId || (agentTaskId !== undefined && item.delegated_agent_task_id === agentTaskId),
        );
        if (task?.project_id !== undefined) setProject(task.project_id);
      })
      .catch(() => undefined);
    return () => {
      cancelled = true;
    };
  }, [taskId, agentTaskId]);

  return project;
}
