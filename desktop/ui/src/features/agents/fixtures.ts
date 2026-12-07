/**
 * Демо-данные артефактов для dev/mock-режима: используются, когда команда
 * `list_artifacts` недоступна (реальный сервер ещё не подключён).
 */

import type { Artifact } from "../../api/types";

/** Демо-набор артефактов (dev/mock-режим). */
export function demoArtifacts(): Artifact[] {
  const t = (h: number): string => new Date(Date.now() - h * 3600_000).toISOString();
  return [
    {
      id: "art-1",
      kind: "report",
      title: "Сводка встречи по бюджету",
      mime_type: "text/markdown",
      content:
        "# Сводка встречи\nОбсуждение бюджета на квартал.\nПункты действий:\n- подготовить бюджет до пятницы\n- назначить ревью плана",
      size_bytes: 2048,
      created_at: t(2),
      created_by: "agent-1",
      current_version: "art-1-v2",
      versions: [
        {
          id: "art-1-v1",
          version: 1,
          summary: "# Сводка встречи\nЧерновик: обсуждение бюджета.\nБез пунктов действий.",
          created_at: t(3),
        },
        {
          id: "art-1-v2",
          version: 2,
          summary:
            "# Сводка встречи\nОбсуждение бюджета на квартал.\nПункты действий:\n- подготовить бюджет до пятницы\n- назначить ревью плана",
          created_at: t(2),
        },
      ],
      agent_task_id: "at-1",
      task_id: "task-2",
      workspace_id: "ws-1",
      review_state: "pending",
    },
    {
      id: "art-2",
      kind: "plan",
      title: "План миграции staging",
      mime_type: "text/markdown",
      content: "# План миграции\n1. Бэкап конфигурации\n2. Обновление env\n3. Рестарт API",
      size_bytes: 1024,
      created_at: t(6),
      created_by: "agent-2",
      current_version: "art-2-v1",
      versions: [
        {
          id: "art-2-v1",
          version: 1,
          summary: "# План миграции\n1. Бэкап конфигурации\n2. Обновление env\n3. Рестарт API",
          created_at: t(6),
        },
      ],
      agent_task_id: "at-2",
      workspace_id: "ws-1",
      review_state: "pending",
    },
    {
      id: "art-3",
      kind: "evidence_package",
      title: "Пакет свидетельств: деплой staging",
      mime_type: "application/json",
      content:
        '{"intent":"deploy staging config","authorization":"mandate-1","execution":"tool-req-1","result":"ok","checks":["evidence:passed"]}',
      size_bytes: 4096,
      created_at: t(26),
      created_by: "agent-1",
      current_version: "art-3-v1",
      versions: [
        {
          id: "art-3-v1",
          version: 1,
          summary:
            '{"intent":"deploy staging config","authorization":"mandate-1","execution":"tool-req-1","result":"ok","checks":["evidence:passed"]}',
          created_at: t(26),
        },
      ],
      task_id: "task-1",
      workspace_id: "ws-1",
      review_state: "approved",
    },
  ];
}
