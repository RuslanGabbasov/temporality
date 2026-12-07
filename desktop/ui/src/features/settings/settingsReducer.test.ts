import { describe, expect, it } from "vitest";

import type { Notification, NotificationSettings } from "../../api/types";
import {
  defaultNotificationSettings,
  knownOrigins,
  normalizeServerUrl,
  notificationClassRank,
  settingsReducer,
  initialSettingsState,
  shouldNotify,
} from "./settingsReducer";

function notification(overrides: Partial<Notification> & { id: string }): Notification {
  return {
    class: "informational",
    priority: "normal",
    title: `Notification ${overrides.id}`,
    created_at: "2026-12-06T09:00:00.000Z",
    read: false,
    ...overrides,
  };
}

const settings: NotificationSettings = {
  do_not_disturb: false,
  min_native_class: "informational",
  per_origin: [],
};

describe("notificationClassRank", () => {
  it("orders classes by significance", () => {
    expect(notificationClassRank("informational")).toBeLessThan(notificationClassRank("progress"));
    expect(notificationClassRank("progress")).toBeLessThan(notificationClassRank("attention"));
    expect(notificationClassRank("attention")).toBeLessThan(notificationClassRank("critical"));
  });
});

describe("shouldNotify", () => {
  it("respects the minimal native class", () => {
    const strict: NotificationSettings = { ...settings, min_native_class: "attention" };
    expect(shouldNotify(notification({ id: "1", class: "progress" }), strict)).toBe(false);
    expect(shouldNotify(notification({ id: "2", class: "attention" }), strict)).toBe(true);
    expect(shouldNotify(notification({ id: "3", class: "critical" }), strict)).toBe(true);
  });

  it("mutes everything except critical/urgent in DND", () => {
    const dnd: NotificationSettings = { ...settings, do_not_disturb: true };
    expect(shouldNotify(notification({ id: "1", class: "attention" }), dnd)).toBe(false);
    expect(shouldNotify(notification({ id: "2", class: "critical" }), dnd)).toBe(true);
    expect(shouldNotify(notification({ id: "3", priority: "urgent" }), dnd)).toBe(true);
  });

  it("honours per-origin overrides", () => {
    const withOverride: NotificationSettings = {
      ...settings,
      per_origin: [["agent-1", false], ["email", true]],
    };
    expect(shouldNotify(notification({ id: "1", origin: "agent-1" }), withOverride)).toBe(false);
    expect(shouldNotify(notification({ id: "2", origin: "email" }), withOverride)).toBe(true);
    expect(shouldNotify(notification({ id: "3", origin: "unknown" }), withOverride)).toBe(true);
  });
});

describe("settingsReducer", () => {
  it("loads settings and clears dirty", () => {
    let state = settingsReducer(initialSettingsState, { type: "set_theme", theme: "dark" });
    expect(state.dirty).toBe(true);
    state = settingsReducer(state, {
      type: "load",
      settings: { theme: "system", do_not_disturb: false, launch_at_login: true },
      notifications: defaultNotificationSettings,
    });
    expect(state.loading).toBe(false);
    expect(state.dirty).toBe(false);
    expect(state.settings.theme).toBe("system");
  });

  it("edits fields and marks dirty", () => {
    let state = settingsReducer(initialSettingsState, { type: "set_theme", theme: "dark" });
    state = settingsReducer(state, { type: "set_launch_at_login", value: false });
    state = settingsReducer(state, { type: "set_min_class", value: "attention" });
    state = settingsReducer(state, { type: "toggle_origin", origin: "agent-1", enabled: false });
    state = settingsReducer(state, { type: "toggle_origin", origin: "agent-1", enabled: true });

    expect(state.settings).toMatchObject({ theme: "dark", launch_at_login: false });
    expect(state.notifications.min_native_class).toBe("attention");
    expect(state.notifications.per_origin).toEqual([["agent-1", true]]);
    expect(state.dirty).toBe(true);
  });

  it("keeps DND in sync between settings and notification settings", () => {
    const state = settingsReducer(initialSettingsState, { type: "set_dnd", value: true });
    expect(state.settings.do_not_disturb).toBe(true);
    expect(state.notifications.do_not_disturb).toBe(true);
  });

  it("tracks the save lifecycle", () => {
    let state = settingsReducer(initialSettingsState, { type: "save_started" });
    expect(state.saving).toBe(true);
    state = settingsReducer(state, { type: "save_finished", at: "2026-12-06T10:00:00.000Z" });
    expect(state).toMatchObject({ saving: false, dirty: false, savedAt: "2026-12-06T10:00:00.000Z" });

    state = settingsReducer(state, { type: "save_started" });
    state = settingsReducer(state, { type: "save_failed", error: "offline" });
    expect(state).toMatchObject({ saving: false, error: "offline" });
  });

  it("clears empty profile id", () => {
    const state = settingsReducer(initialSettingsState, { type: "set_server_profile", profileId: "" });
    expect(state.settings.server_profile_id).toBeUndefined();
  });

  it("sets and clears the server URL", () => {
    let state = settingsReducer(initialSettingsState, {
      type: "set_server_url",
      url: "  http://localhost:8090  ",
    });
    expect(state.settings.server_url).toBe("http://localhost:8090");
    expect(state.dirty).toBe(true);

    state = settingsReducer(state, { type: "set_server_url", url: "" });
    expect(state.settings.server_url).toBeUndefined();
  });
});

describe("knownOrigins", () => {
  it("merges configured and observed origins", () => {
    const origins = knownOrigins(["agent-2", undefined, ""], [["agent-1", true]]);
    expect(origins).toEqual(["agent-1", "agent-2"]);
  });
});

describe("normalizeServerUrl", () => {
  it("accepts http and https and strips trailing slashes", () => {
    expect(normalizeServerUrl("http://localhost:8090/")).toEqual({
      url: "http://localhost:8090",
      scheme: "http",
      eventsScheme: "ws",
    });
    expect(normalizeServerUrl("https://server.example.com/base///")).toEqual({
      url: "https://server.example.com/base",
      scheme: "https",
      eventsScheme: "wss",
    });
    expect(normalizeServerUrl("  https://server.example.com:8443  ")).toEqual({
      url: "https://server.example.com:8443",
      scheme: "https",
      eventsScheme: "wss",
    });
  });

  it("maps https to wss events scheme", () => {
    expect(normalizeServerUrl("https://server.example.com")?.eventsScheme).toBe("wss");
    expect(normalizeServerUrl("http://server.example.com")?.eventsScheme).toBe("ws");
    expect(normalizeServerUrl("HTTPS://server.example.com")?.scheme).toBe("https");
  });

  it("treats empty value as the default address", () => {
    expect(normalizeServerUrl(undefined)).toEqual({ url: undefined, scheme: "http", eventsScheme: "ws" });
    expect(normalizeServerUrl("   ")).toEqual({ url: undefined, scheme: "http", eventsScheme: "ws" });
  });

  it("rejects other schemes and malformed urls", () => {
    expect(normalizeServerUrl("ws://server.example.com")).toBeNull();
    expect(normalizeServerUrl("wss://server.example.com")).toBeNull();
    expect(normalizeServerUrl("ftp://server.example.com")).toBeNull();
    expect(normalizeServerUrl("http://")).toBeNull();
    expect(normalizeServerUrl("https://example.com:badport")).toBeNull();
  });

  it("accepts host without scheme by assuming http://", () => {
    expect(normalizeServerUrl("server.example.com")).toEqual({
      url: "http://server.example.com",
      scheme: "http",
      eventsScheme: "ws",
    });
    expect(normalizeServerUrl("172.16.44.103:3000/kernel-api")?.url).toBe(
      "http://172.16.44.103:3000/kernel-api",
    );
  });
});
