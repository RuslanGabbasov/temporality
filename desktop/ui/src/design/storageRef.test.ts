import { describe, expect, it } from "vitest";

import { formatStorageRef, parseStorageRef } from "./storageRef";

describe("parseStorageRef", () => {
  it("reads project, area and path", () => {
    expect(parseStorageRef("storage://omni/workspace/reports/report.md")).toEqual({
      project: "omni",
      area: "workspace",
      path: "reports/report.md",
    });
  });

  it("accepts the cache area and an empty path (area root)", () => {
    expect(parseStorageRef("storage://omni/cache")).toEqual({
      project: "omni",
      area: "cache",
      path: "",
    });
    expect(parseStorageRef("storage://omni/cache/")).toEqual({
      project: "omni",
      area: "cache",
      path: "",
    });
  });

  it("allows a link without a project", () => {
    expect(parseStorageRef("storage://workspace/tmp")).toEqual({
      project: undefined,
      area: "workspace",
      path: "tmp",
    });
  });

  it("decodes percent-encoded path segments", () => {
    expect(parseStorageRef("storage://omni/workspace/%D0%BE%D1%82%D1%87%D1%91%D1%82.md")).toEqual({
      project: "omni",
      area: "workspace",
      path: "отчёт.md",
    });
  });

  it("rejects non-storage hrefs and unknown areas", () => {
    expect(parseStorageRef(undefined)).toBeNull();
    expect(parseStorageRef("https://example.com/x")).toBeNull();
    expect(parseStorageRef("artifact:a-1")).toBeNull();
    expect(parseStorageRef("storage://omni/scratch/x")).toBeNull();
    expect(parseStorageRef("storage:///workspace/x")).toEqual({
      project: undefined,
      area: "workspace",
      path: "x",
    });
  });
});

describe("formatStorageRef", () => {
  it("round-trips through parseStorageRef", () => {
    const ref = { project: "omni", area: "workspace" as const, path: "a b/отчёт.md" };
    expect(parseStorageRef(formatStorageRef(ref))).toEqual(ref);
  });

  it("omits the project when it is not set", () => {
    expect(formatStorageRef({ area: "cache", path: "" })).toBe("storage://cache");
  });
});
