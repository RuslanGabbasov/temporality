/**
 * Логика «Среды исполнения» (§13): состояния доступности (§3.3), поиск своей
 * workstation-среды (§13.1), связь мандатов с целью (§13.4), ssh-Settings (§3.4).
 */

import { describe, expect, it } from "vitest";

import type { DesktopMandate, ExecutionTarget, ExecutionWorkspace } from "../../api/types";
import {
  availabilityUpdate,
  buildCreateTargetCommand,
  connectionLabelKey,
  connectionTone,
  emptySshDraft,
  findWorkstationTarget,
  formatLastSeen,
  isRevoked,
  limitsSummary,
  mandateRelatedToTarget,
  scopeRefId,
  shortId,
  sshSettings,
  trustTone,
  typeLabelKey,
} from "./targetsModel";

function target(overrides: Partial<ExecutionTarget> = {}): ExecutionTarget {
  return {
    id: "ws-n1",
    owner_id: "u1",
    name: "MacBook",
    type: "workstation",
    adapter: "desktop-connector",
    trust_level: "standard",
    enabled: true,
    capabilities: ["shell.exec"],
    node_id: "n1",
    registered_at: "2026-12-01T10:00:00Z",
    updated_at: "2026-12-01T10:00:00Z",
    connection_state: "online",
    workspaces_count: 1,
    ...overrides,
  };
}

function mandate(overrides: Partial<DesktopMandate> = {}): DesktopMandate {
  return {
    id: "mand-1",
    scope: { kind: "node", node_id: "n1" },
    limits: { allowed_tools: ["shell.exec", "fs.read"] },
    issued_by: "u1",
    revoked: false,
    ...overrides,
  };
}

describe("connection state view (§3.3)", () => {
  it("тона бейджей состояний", () => {
    expect(connectionTone("online")).toBe("success");
    expect(connectionTone("unavailable")).toBe("warning");
    expect(connectionTone("revoked")).toBe("danger");
    expect(connectionTone("disabled")).toBe("neutral");
    expect(connectionTone("offline")).toBe("neutral");
  });

  it("ключи локализации состояний и типов", () => {
    expect(connectionLabelKey("online")).toBe("execenv.state.online");
    expect(connectionLabelKey("revoked")).toBe("execenv.state.revoked");
    expect(typeLabelKey("workstation")).toBe("execenv.type.workstation");
    expect(trustTone("trusted")).toBe("success");
    expect(trustTone("untrusted")).toBe("danger");
    expect(trustTone("standard")).toBe("neutral");
  });
});

describe("workstation-среда (§13.1)", () => {
  it("находит свою машину: тип workstation с node_id (id вида ws-<nodeID>)", () => {
    const own = target({ id: "ws-n1", node_id: "n1" });
    const noNode = target({ id: "ws-x", node_id: undefined });
    expect(findWorkstationTarget([noNode, own, target({ type: "server" })])?.id).toBe("ws-n1");
  });

  it("без workstation-среды — undefined", () => {
    expect(findWorkstationTarget([target({ type: "native", node_id: undefined })])).toBeUndefined();
  });

  it("доступность переводится в availability paused|enabled (§3.5)", () => {
    expect(availabilityUpdate(target(), false)).toEqual({ target_id: "ws-n1", availability: "paused" });
    expect(availabilityUpdate(target({ enabled: false }), true)).toEqual({
      target_id: "ws-n1",
      availability: "enabled",
    });
  });

  it("отозванная регистрация определяется по revoked_at", () => {
    expect(isRevoked(target())).toBe(false);
    expect(isRevoked(target({ revoked_at: "2026-12-02T10:00:00Z" }))).toBe(true);
  });
});

describe("мандаты (§13.4)", () => {
  const workspaces: ExecutionWorkspace[] = [
    {
      id: "exws-1",
      target_id: "ws-n1",
      owner_id: "u1",
      name: "repo",
      kind: "repository",
      root_path: "/home/user/repo",
      created_at: "2026-12-01T10:00:00Z",
      updated_at: "2026-12-01T10:00:00Z",
    },
  ];

  it("связь по области node и workspace", () => {
    expect(mandateRelatedToTarget(mandate(), target(), workspaces)).toBe(true);
    expect(
      mandateRelatedToTarget(mandate({ scope: { kind: "workspace", workspace_id: "exws-1" } }), target(), workspaces),
    ).toBe(true);
    expect(
      mandateRelatedToTarget(mandate({ scope: { kind: "node", node_id: "other" } }), target(), workspaces),
    ).toBe(false);
    expect(mandateRelatedToTarget(mandate({ scope: { kind: "task", task_id: "t1" } }), target(), workspaces)).toBe(
      false,
    );
  });

  it("идентификатор области действия и сводка ограничений", () => {
    expect(scopeRefId({ kind: "task", task_id: "t1" })).toBe("t1");
    expect(scopeRefId({ kind: "tool_request" })).toBe("");
    expect(limitsSummary({ allowed_tools: ["a", "b"], max_cost: 5 })).toBe("allowed_tools (2) · max_cost: 5");
    expect(limitsSummary({})).toBe("");
    expect(shortId("mand-1234567890-abcdef012345")).toBe("mand-1234567…");
    expect(shortId("mand-1")).toBe("mand-1");
  });
});

describe("форма регистрации среды (§3.1, §3.4)", () => {
  it("пустые ssh-параметры не передаются; секретов в Settings нет", () => {
    expect(sshSettings(emptySshDraft)).toBeUndefined();
    const settings = sshSettings({ ...emptySshDraft, host: "dev.example", credential_ref: "ssh://deploy-key" });
    expect(settings).toEqual({ host: "dev.example", credential_ref: "ssh://deploy-key" });
    expect(Object.keys(settings ?? {})).not.toContain("password");
  });

  it("команда регистрации: имя обязательно, Settings — только для ssh", () => {
    expect(
      buildCreateTargetCommand({ name: "  ", type: "server", adapter: "ssh", trust: "standard", ssh: emptySshDraft }),
    ).toBeNull();
    const sshCmd = buildCreateTargetCommand({
      name: " build-01 ",
      type: "server",
      adapter: "ssh",
      trust: "trusted",
      ssh: { ...emptySshDraft, host: "build.example", port: "22", user: "ci" },
    });
    expect(sshCmd).toEqual({
      name: "build-01",
      type: "server",
      adapter: "ssh",
      trust_level: "trusted",
      settings: { host: "build.example", port: "22", user: "ci" },
    });
    const nativeCmd = buildCreateTargetCommand({
      name: "vm-1",
      type: "vm",
      adapter: "desktop-connector",
      trust: "standard",
      ssh: { ...emptySshDraft, host: "ignored.example" },
    });
    expect(nativeCmd?.settings).toBeUndefined();
  });
});

describe("formatLastSeen", () => {
  it("пустое значение — прочерк, иначе локальное время", () => {
    expect(formatLastSeen(undefined)).toBe("—");
    expect(formatLastSeen("")).toBe("—");
    expect(formatLastSeen("2026-12-01T10:00:00Z")).not.toBe("—");
  });
});
