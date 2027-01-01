import { describe, expect, it } from "vitest";

import { TRAY_NAVIGATE_EVENT, TRAY_NEW_SESSION_EVENT, trayNavigateTarget } from "./trayNavigation";

// Контракт с оболочкой (src-tauri/src/tray.rs): событие ломается молча —
// кнопка в трей просто не делает ничего, — поэтому значения закреплены здесь.
describe("контракт трей-меню", () => {
  it("имена событий совпадают с тем, что шлёт оболочка", () => {
    expect(TRAY_NAVIGATE_EVENT).toBe("shell://navigate");
    expect(TRAY_NEW_SESSION_EVENT).toBe("shell://new-session");
  });

  it("цели из меню распознаются, чужие — нет", () => {
    expect(trayNavigateTarget("attention")).toBe("attention");
    expect(trayNavigateTarget("runs")).toBe("runs");
    expect(trayNavigateTarget("settings")).toBe("settings");
  });

  it("разделов прошлой версии продукта в контракте больше нет", () => {
    expect(trayNavigateTarget("supervisor")).toBeNull();
    expect(trayNavigateTarget("waiting-for-me")).toBeNull();
    expect(trayNavigateTarget("quick-task")).toBeNull();
    expect(trayNavigateTarget(undefined)).toBeNull();
    expect(trayNavigateTarget({ area: "runs" })).toBeNull();
  });
});
