// @vitest-environment jsdom
/**
 * Сигнал «снимок состояния применён» (§16.3): списки из State Sync (проекты,
 * агенты) перечитываются после загрузки bootstrap-снимка, а не остаются
 * пустыми до перезапуска. Регрессия «пустые списки агентов и проектов при
 * начале нового диалога»: invoke при монтировании экрана выигрывал гонку у
 * асинхронного снимка, а фаза подключения приходит раньше него (рукопожатие
 * WS быстрее HTTP-снимка).
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { MockDesktopClient } from "../api/mock";
import { setDesktopClient, type DesktopClient } from "../api/client";
import { useReloadOnStateSnapshot } from "./useAsync";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let container: HTMLElement;
let client: MockDesktopClient;

function Probe({ onReload }: { onReload: () => void }) {
  useReloadOnStateSnapshot(onReload);
  return null;
}

beforeEach(() => {
  client = new MockDesktopClient();
  setDesktopClient(client);
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(async () => {
  await act(async () => {
    root.unmount();
  });
  container.remove();
  setDesktopClient(null);
});

describe("useReloadOnStateSnapshot", () => {
  it("перечитывает данные по сигналу «снимок применён» и отписывается при размонтировании", async () => {
    const onReload = vi.fn();
    await act(async () => {
      root.render(<Probe onReload={onReload} />);
    });
    expect(onReload).not.toHaveBeenCalled();

    await act(async () => {
      client.notifyStateSnapshot();
    });
    expect(onReload).toHaveBeenCalledTimes(1);

    await act(async () => {
      root.unmount();
    });
    await act(async () => {
      client.notifyStateSnapshot();
    });
    expect(onReload).toHaveBeenCalledTimes(1);
  });

  it("транспорт без сигнала не ломает хук (сигнал опционален)", async () => {
    const bare: DesktopClient = {
      invoke: vi.fn(async () => []) as unknown as DesktopClient["invoke"],
      subscribe: () => () => undefined,
      send: () => undefined,
    };
    setDesktopClient(bare);
    const onReload = vi.fn();
    await act(async () => {
      root.render(<Probe onReload={onReload} />);
    });
    expect(onReload).not.toHaveBeenCalled();
  });
});
