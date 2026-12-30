import { afterEach, describe, expect, it, vi } from "vitest";

import { setDesktopClient, type DesktopClient } from "./client";
import { updateAppSettings } from "./settings";
import type { AppSettings } from "./types";

const current: AppSettings = {
  theme: "dark",
  language: "ru",
  server_url: "http://localhost:8090",
  server_profile_id: "profile-1",
  last_login: "ruslan",
  do_not_disturb: true,
  launch_at_login: false,
  active_project_id: "project-1",
};

function clientWith(invoke: ReturnType<typeof vi.fn>): DesktopClient {
  return {
    invoke: invoke as DesktopClient["invoke"],
    subscribe: () => () => undefined,
    send: () => undefined,
  };
}

afterEach(() => setDesktopClient(null));

describe("updateAppSettings", () => {
  it("дополняет частичный patch текущими настройками", async () => {
    const invoke = vi.fn();
    invoke.mockResolvedValueOnce(current);
    invoke.mockImplementationOnce((_cmd, args) => args.settings);
    setDesktopClient(clientWith(invoke));

    const saved = await updateAppSettings({ server_url: "http://localhost:9000" });

    expect(saved).toEqual({ ...current, server_url: "http://localhost:9000" });
    expect(invoke).toHaveBeenNthCalledWith(1, "get_settings", {});
    expect(invoke).toHaveBeenNthCalledWith(2, "update_settings", {
      settings: { ...current, server_url: "http://localhost:9000" },
    });
  });
});
