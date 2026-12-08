import { afterEach, describe, expect, it } from "vitest";

import { setDesktopClient, type DesktopClient } from "../../api/client";
import type { ServerMessage } from "../../api/types";
import {
  archiveGoal,
  createBudget,
  createStage,
  loadActivityPage,
  loadTeamData,
  postDiscussionMessage,
  transitionStage,
} from "./api";

/** Тестовый клиент: отдаёт серверные формы Team OS и запоминает команды. */
class FakeTeamClient implements DesktopClient {
  commands: Array<{ cmd: string; args?: Record<string, unknown> }> = [];

  async invoke<T>(cmd: string, args?: Record<string, unknown>): Promise<T> {
    this.commands.push({ cmd, args });
    switch (cmd) {
      case "list_tasks":
      case "list_agent_tasks":
      case "list_goals":
        return [] as T;
      case "list_workspaces":
        // Снимок State Sync (fallback при offline).
        return [
          {
            id: "ws-1",
            name: "Команда",
            members: [{ person_id: "person-1", role: "owner" }],
            goal_ids: [],
            task_ids: [],
            project_ids: [],
            agent_ids: [],
            artifact_ids: [],
            created_at: "2026-12-01T00:00:00Z",
            updated_at: "2026-12-06T00:00:00Z",
          },
        ] as T;
      case "team_list_workspaces":
        return [
          {
            id: "ws-1",
            name: "Команда",
            status: "active",
            members: [{ person_id: "person-1", role: "owner" }],
            goal_ids: ["g-1"],
            task_ids: [],
            project_ids: [],
            agent_ids: [],
            artifact_ids: [],
            stage_ids: ["st-1"],
            progress: 45,
            created_at: "2026-12-01T00:00:00Z",
            updated_at: "2026-12-06T00:00:00Z",
          },
        ] as T;
      case "team_list_goals":
        return [
          {
            id: "g-1",
            workspace_id: "ws-1",
            title: "Цель",
            status: "active",
            progress: 60,
            criteria: [{ id: "c-1", kind: "checkbox", title: "Готово", done: true }],
            updated_at: "2026-12-06T00:00:00Z",
          },
        ] as T;
      case "team_list_stages":
        return [
          { id: "st-1", workspace_id: "ws-1", title: "Этап", position: 0, status: "active" },
        ] as T;
      case "team_list_discussions":
        return [
          { id: "d-1", workspace_id: "ws-1", title: "Тема", state: "open", message_count: 1 },
        ] as T;
      case "team_list_budgets":
        return [
          { id: "b-1", scope_kind: "workspace", scope_id: "ws-1", limit_usd: 100, on_exceed: "warn" },
        ] as T;
      case "team_cost_summary":
        return {
          scope: "workspace",
          scope_id: "ws-1",
          workspace_id: "ws-1",
          complete: false,
          note: "журнал не запечатан",
          spend: { total_cost_usd: 42.5, total_tokens: 1000, run_count: 3 },
          budgets: [],
        } as T;
      case "team_activity":
        return (args?.cursor !== undefined
          ? { items: [{ id: 1, kind: "goal.created", actor: "person-1", occurred_at: "2026-12-05T00:00:00Z", workspace_id: "ws-1" }], next_cursor: "", has_more: false }
          : { items: [{ id: 2, kind: "task.updated", actor: "person-2", occurred_at: "2026-12-06T00:00:00Z", workspace_id: "ws-1" }], next_cursor: "1", has_more: true }) as T;
      case "get_server_auth":
        return { user_id: "person-1" } as T;
      case "team_create_stage":
        return {
          id: "st-2",
          workspace_id: args?.workspace_id,
          title: (args?.body as { title?: string })?.title ?? "Этап",
          position: 1,
          status: "planned",
        } as T;
      case "team_transition_stage":
        return { id: args?.stage_id, title: "Этап", position: 0, status: args?.status } as T;
      case "team_create_budget":
        return { id: "b-2", ...(args?.body as object) } as T;
      case "team_post_discussion_message":
        return {
          id: 3,
          discussion_id: args?.discussion_id,
          author_kind: args?.author_kind,
          body: args?.body,
        } as T;
      default:
        throw new Error(`unexpected command: ${cmd}`);
    }
  }

  subscribe(_handler: (msg: ServerMessage) => void): () => void {
    return () => undefined;
  }

  send(): void {
    // не используется
  }
}

afterEach(() => {
  setDesktopClient(null);
});

describe("loadTeamData (live)", () => {
  it("собирает bundle из серверных команд Team OS", async () => {
    const client = new FakeTeamClient();
    setDesktopClient(client);
    const data = await loadTeamData();
    expect(data.currentUser).toBe("person-1");
    expect(data.bundles).toHaveLength(1);
    const bundle = data.bundles[0];
    expect(bundle.workspace.progress).toBe(45);
    expect(bundle.stages).toHaveLength(1);
    expect(bundle.discussions[0]).toMatchObject({ state: "open", message_count: 1 });
    // Счётчик бюджета: лимит из budgets + затраты из cost.spend.
    expect(bundle.budget).toEqual({ limit_usd: 100, used_usd: 42.5, limit_tokens: undefined, used_tokens: 1000 });
    expect(bundle.cost?.complete).toBe(false);
    // В реальном режиме решений и зависимостей из desktop-view нет.
    expect(bundle.decisions).toEqual([]);
    expect(data.goals[0].progress).toBe(60);
    // Активность загружается отдельно (по выбранному workspace).
    expect(data.activity).toEqual([]);
    const listCommands = client.commands.filter((c) => c.cmd.startsWith("team_list"));
    expect(listCommands.map((c) => c.cmd)).toEqual([
      "team_list_workspaces",
      "team_list_goals",
      "team_list_stages",
      "team_list_discussions",
      "team_list_budgets",
    ]);
    expect(client.commands.find((c) => c.cmd === "team_cost_summary")?.args).toEqual({
      scope: "workspace",
      scope_id: "ws-1",
    });
  });

  it("деградирует к снимку, если REST-списки недоступны", async () => {
    const client = new FakeTeamClient();
    const originalInvoke = client.invoke.bind(client);
    client.invoke = async <T>(cmd: string, args?: Record<string, unknown>) => {
      if (cmd === "team_list_workspaces" || cmd === "team_list_goals") {
        throw new Error("offline");
      }
      return originalInvoke<T>(cmd, args);
    };
    setDesktopClient(client);
    const data = await loadTeamData();
    expect(data.bundles).toHaveLength(1); // из снимка list_workspaces
    expect(data.goals).toHaveLength(0); // снимок list_goals вернул []
  });
});

describe("loadActivityPage", () => {
  it("маппит серверную страницу и передаёт курсор", async () => {
    const client = new FakeTeamClient();
    setDesktopClient(client);
    const first = await loadActivityPage("ws-1");
    expect(first.items[0]).toMatchObject({
      id: "2",
      event_type: "task.updated",
      workspace_id: "ws-1",
    });
    expect(first.next_cursor).toBe("1");
    expect(first.has_more).toBe(true);

    const second = await loadActivityPage("ws-1", first.next_cursor);
    expect(second.items[0].id).toBe("1");
    expect(second.has_more).toBe(false);
    expect(client.commands[1].args).toEqual({ workspace_id: "ws-1", cursor: "1", limit: 20 });
  });
});

describe("мутации Team OS", () => {
  it("createStage кладёт body с названием", async () => {
    const client = new FakeTeamClient();
    setDesktopClient(client);
    await createStage("ws-1", "Новый этап");
    expect(client.commands[0]).toEqual({
      cmd: "team_create_stage",
      args: { workspace_id: "ws-1", body: { title: "Новый этап" } },
    });
  });

  it("transitionStage передаёт статус машины переходов", async () => {
    const client = new FakeTeamClient();
    setDesktopClient(client);
    await transitionStage("st-1", "completed");
    expect(client.commands[0].args).toEqual({ stage_id: "st-1", status: "completed" });
  });

  it("createBudget кладёт scope и лимит", async () => {
    const client = new FakeTeamClient();
    setDesktopClient(client);
    await createBudget("workspace", "ws-1", { limit_usd: 250, on_exceed: "warn" });
    expect(client.commands[0].args).toEqual({
      body: { scope_kind: "workspace", scope_id: "ws-1", limit_usd: 250, on_exceed: "warn" },
    });
  });

  it("postDiscussionMessage шлёт author_kind=human", async () => {
    const client = new FakeTeamClient();
    setDesktopClient(client);
    await postDiscussionMessage("d-1", "готово");
    expect(client.commands[0].args).toEqual({
      discussion_id: "d-1",
      body: "готово",
      author_kind: "human",
    });
  });

  it("archiveGoal возвращает false при ошибке сервера", async () => {
    const client = new FakeTeamClient();
    setDesktopClient(client);
    expect(await archiveGoal("g-1")).toBe(false); // unexpected command → ошибка
    expect(client.commands[0].cmd).toBe("team_archive_goal");
  });
});
