import { describe, expect, it } from "vitest";

import { parseWindowRoute } from "./windowRoute";

describe("parseWindowRoute", () => {
  it("main window stays the main app", () => {
    expect(parseWindowRoute("main", null)).toEqual({ kind: "main" });
    expect(parseWindowRoute("main", { kind: "review", artifactId: "a1" })).toEqual({ kind: "main" });
  });

  it("review window takes the artifact id from the payload", () => {
    expect(parseWindowRoute("review-a1", { kind: "review", artifactId: "a1", title: "Отчёт" })).toEqual({
      kind: "review",
      artifactId: "a1",
      title: "Отчёт",
    });
  });

  it("review window falls back to the label suffix without a payload", () => {
    expect(parseWindowRoute("review-a1", null)).toEqual({
      kind: "review",
      artifactId: "a1",
      title: undefined,
    });
  });

  it("storage window carries the place to open", () => {
    expect(
      parseWindowRoute("storage", {
        kind: "storage",
        project: "omni",
        area: "workspace",
        path: "reports",
      }),
    ).toEqual({ kind: "storage", project: "omni", area: "workspace", path: "reports" });
  });

  it("storage window drops unknown areas and missing payload fields", () => {
    expect(parseWindowRoute("storage", { kind: "storage", area: "scratch" })).toEqual({
      kind: "storage",
      project: undefined,
      area: undefined,
      path: undefined,
    });
    expect(parseWindowRoute("storage", null)).toEqual({
      kind: "storage",
      project: undefined,
      area: undefined,
      path: undefined,
    });
  });
});
