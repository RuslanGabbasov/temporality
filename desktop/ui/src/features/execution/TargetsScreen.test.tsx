/**
 * Smoke-тесты экрана «Среды исполнения» (§13.2): карточка среды (§3.4),
 * рабочие области и активные мандаты (§13.4), управление доступностью (§3.5),
 * форма регистрации без секретов (§3.4). Рендер в строки — по образцу
 * features/hitl/HitlRequestCard.test.tsx.
 */

import { beforeEach, describe, expect, it } from "vitest";
import { createElement } from "react";
import { renderToString } from "react-dom/server";

import type { DesktopMandate, ExecutionTarget, ExecutionTargetDetail } from "../../api/types";
import { setLocale } from "../../i18n";
import { ExecutionEnvsScreen } from "./index";
import { TargetCard } from "./TargetCard";
import { TargetCreateFields } from "./TargetCreateForm";
import { TargetDetailView } from "./TargetDetailView";
import { emptySshDraft, type TargetCreateDraft } from "./targetsModel";

function target(overrides: Partial<ExecutionTarget> = {}): ExecutionTarget {
  return {
    id: "ws-n1",
    owner_id: "u1",
    name: "MacBook Pro",
    type: "workstation",
    adapter: "desktop-connector",
    trust_level: "standard",
    enabled: true,
    capabilities: ["shell.exec", "fs.read"],
    node_id: "node-1",
    registered_at: "2026-12-01T10:00:00Z",
    updated_at: "2026-12-02T09:00:00Z",
    connection_state: "online",
    workspaces_count: 1,
    ...overrides,
  };
}

function detail(overrides: Partial<ExecutionTargetDetail> = {}): ExecutionTargetDetail {
  return {
    target: target(),
    workspaces: [
      {
        id: "exws-1",
        target_id: "ws-n1",
        owner_id: "u1",
        name: "Temporality",
        kind: "repository",
        root_path: "/home/user/Projects/temporality",
        created_at: "2026-12-01T10:05:00Z",
        updated_at: "2026-12-01T10:05:00Z",
      },
    ],
    active_sessions: 2,
    last_seen_at: "2026-12-16T08:30:00Z",
    ...overrides,
  };
}

const mandates: DesktopMandate[] = [
  {
    id: "mand-1",
    scope: { kind: "node", node_id: "node-1" },
    limits: { allowed_tools: ["shell.exec"] },
    issued_by: "u1",
    expires_at: "2026-12-17T00:00:00Z",
    revoked: false,
  },
  {
    id: "mand-2",
    scope: { kind: "task", task_id: "task-9" },
    limits: {},
    issued_by: "u1",
    revoked: false,
  },
];

function detailView(d: ExecutionTargetDetail = detail(), list: DesktopMandate[] = mandates): string {
  return renderToString(
    createElement(TargetDetailView, {
      detail: d,
      mandates: list,
      onBack: () => {},
      onRename: () => {},
      onToggleAvailability: () => {},
      onRevokeTarget: () => {},
      onAddWorkspace: () => {},
      onDeleteWorkspace: () => {},
      onRevokeMandate: () => {},
    }),
  );
}

beforeEach(() => {
  setLocale("ru");
});

describe("TargetCard", () => {
  it("показывает имя, тип, доверие, состояние и действия", () => {
    const html = renderToString(
      createElement(TargetCard, {
        target: target(),
        onOpen: () => {},
        onToggleAvailability: () => {},
        onRevoke: () => {},
        onReinstate: () => {},
        onDelete: () => {},
      }),
    );
    expect(html).toContain("MacBook Pro");
    expect(html).toContain("Рабочая станция");
    expect(html).toContain("Доступна");
    expect(html).toContain("Приостановить");
    expect(html).toContain("Отозвать");
    expect(html).toContain("Открыть");
    // Удаление — только для отозванных (§3.5): активная среда удаляется
    // только через предварительный отзыв.
    expect(html).not.toContain("Удалить");
  });

  it("отозванная среда получает кнопку удаления вместо действий паузы и отзыва", () => {
    const html = renderToString(
      createElement(TargetCard, {
        target: target({ revoked_at: "2026-12-10T10:00:00Z", connection_state: "revoked" }),
        onOpen: () => {},
        onToggleAvailability: () => {},
        onRevoke: () => {},
        onReinstate: () => {},
        onDelete: () => {},
      }),
    );
    expect(html).toContain("Отозвана");
    expect(html).not.toContain("Приостановить");
    expect(html).toContain("Удалить");
    expect(html).toContain("Вернуть в строй");
    expect(html).toContain("Открыть");
  });
});

describe("TargetDetailView (§3.4)", () => {
  it("карточка среды: имя, подключение, сессии, возможности, рабочие области", () => {
    const html = detailView(
      detail({
        workspaces: [
          {
            id: "exws-1",
            target_id: "ws-n1",
            owner_id: "u1",
            name: "Temporality",
            kind: "repository",
            root_path: "/home/user/Projects/temporality",
            connection: {
              host: "10.0.0.9",
              port: 22,
              user: "deploy",
              credential_ref: "ssh-srv99",
              host_key_fingerprint: "SHA256:abc",
            },
            created_at: "2026-12-01T10:05:00Z",
            updated_at: "2026-12-01T10:05:00Z",
          },
        ],
      }),
    );
    expect(html).toContain("MacBook Pro");
    expect(html).toContain("connector");
    expect(html).toContain("node-1");
    expect(html).toContain("shell.exec");
    expect(html).toContain("Temporality");
    expect(html).toContain("/home/user/Projects/temporality");
    expect(html).toContain("Репозиторий");
    // Подключение рабочей области (§2.2): метаданные без секретов (§9).
    expect(html).toContain("deploy@10.0.0.9:22");
    expect(html).toContain("ssh-srv99");
    expect(html).toContain("SHA256:abc");
    // §3.5/§9.2: вместо счётчика активных сессий — компактный список сессий
    // из `GET /v1/desktop/sessions`; без данных — честное «нет данных» (§2.5).
    expect(html).toContain("Сессии");
    expect(html).toContain("Сессий нет");
  });

  it("активные мандаты (§13.4): таблица, связь с средой, отзыв одним действием", () => {
    const html = detailView();
    expect(html).toContain("Активные мандаты");
    expect(html).toContain("эта среда");
    expect(html).toContain("mand-1");
    expect(html).toContain("Истекает");
    expect(html).toContain("Отозвать");
  });

  it("отозванная среда показывает уведомление и скрывает действия (§3.5)", () => {
    const html = detailView(
      detail({ target: target({ revoked_at: "2026-12-10T10:00:00Z", connection_state: "revoked" }) }),
      [],
    );
    expect(html).toContain("Регистрация отозвана");
    expect(html).toContain("Активных мандатов нет");
    expect(html).not.toContain("Приостановить");
  });

  // Настройки подключения (§2.2, §4.3) — атрибут рабочей области ssh-среды:
  // без них область создаётся, но остаётся неисполнимой (нет host/ключа).
  it("ssh-среда показывает поля подключения в форме рабочей области", () => {
    const html = detailView(
      detail({ target: target({ adapter: "ssh", type: "server" }), workspaces: [] }),
      [],
    );
    expect(html).toContain("Параметры подключения SSH");
    expect(html).toContain("Хост");
  });

  // Наследование подключения (§2.2): настроенное подключение не спрашивают
  // повторно — форма рабочей области сокращается до имени/вида/пути.
  it("настроенное подключение: форма рабочей области без ssh-полей (наследование)", () => {
    const html = detailView(
      detail({
        target: target({ adapter: "ssh", type: "server" }),
        workspaces: [
          {
            id: "exws-1",
            target_id: "ws-n1",
            owner_id: "u1",
            name: "Основная",
            kind: "directory",
            root_path: "/srv/app",
            connection: { host: "10.0.0.9", user: "deploy", credential_ref: "ssh-srv99" },
            created_at: "2026-12-01T10:05:00Z",
            updated_at: "2026-12-01T10:05:00Z",
          },
        ],
      }),
      [],
    );
    expect(html).not.toContain("Параметры подключения SSH");
    expect(html).toContain("Подключение наследуется");
  });

  it("не-ssh среда не показывает поля подключения в форме рабочей области", () => {
    const html = detailView();
    expect(html).not.toContain("Параметры подключения SSH");
  });
});

describe("TargetCreateFields (§3.1, §3.4)", () => {
  const draft: TargetCreateDraft = {
    name: "build-01",
    type: "server",
    adapter: "ssh",
    trust: "standard",
    ssh: emptySshDraft,
  };

  it("ssh-адаптер показывает параметры подключения без секретов", () => {
    const html = renderToString(
      createElement(TargetCreateFields, { draft, onChange: () => {} }),
    );
    expect(html).toContain("Параметры подключения SSH");
    expect(html).toContain("Отпечаток ключа хоста");
    // Форма среды не содержит ввода значений секретов — только ссылка (§3.4);
    // значение вводится один раз в разделе «Учётные данные» (§9).
    expect(html).toContain("Ключи и пароли хранит Credential Broker");
    expect(html).toContain("— выбрать учётную запись —");
    expect(html).not.toContain('type="password"');
    expect(html).not.toContain("execenv-secret-value");
  });

  it("credential_ref выбирается из учётных данных и создаётся на месте", () => {
    const html = renderToString(
      createElement(TargetCreateFields, {
        draft,
        onChange: () => {},
        secrets: [
          { id: "s1", name: "vm-ssh-key", provider: "builtin", has_value: true },
          { id: "s2", name: "pending-key", provider: "builtin", has_value: false },
        ],
      }),
    );
    // Предлагаются только записи с записанным значением + создание новой.
    expect(html).toContain("vm-ssh-key");
    expect(html).not.toContain("pending-key");
    expect(html).toContain("Создать новую учётную запись");
  });

  it("не-ssh адаптер скрывает ssh-параметры", () => {
    const html = renderToString(
      createElement(TargetCreateFields, { draft: { ...draft, adapter: "desktop-connector" }, onChange: () => {} }),
    );
    expect(html).not.toContain("Параметры подключения SSH");
    expect(html).toContain("build-01");
  });
});

describe("ExecutionEnvsScreen", () => {
  it("первый рендер: заголовок раздела и загрузка реестра", () => {
    const html = renderToString(createElement(ExecutionEnvsScreen));
    expect(html).toContain("Среды исполнения");
    expect(html).toContain("Загрузка реестра");
    expect(html).toContain("Добавить среду");
  });
});
