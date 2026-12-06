import { describe, expect, it } from "vitest";

import { isThemeSetting, resolveTheme } from "./theme";

describe("resolveTheme", () => {
  it("follows the OS in system mode", () => {
    expect(resolveTheme("system", true)).toBe("dark");
    expect(resolveTheme("system", false)).toBe("light");
  });

  it("honours explicit settings regardless of OS", () => {
    expect(resolveTheme("light", true)).toBe("light");
    expect(resolveTheme("dark", false)).toBe("dark");
  });
});

describe("isThemeSetting", () => {
  it("accepts only known values", () => {
    expect(isThemeSetting("system")).toBe(true);
    expect(isThemeSetting("dark")).toBe(true);
    expect(isThemeSetting("blue")).toBe(false);
    expect(isThemeSetting(null)).toBe(false);
  });
});
