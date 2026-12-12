import { describe, expect, it } from "vitest";

import { getActiveProjectId, setActiveProject, subscribeActiveProject } from "./activeProject";

describe("activeProject", () => {
  it("оповещает подписчиков о смене текущего проекта", async () => {
    const seen: Array<string | undefined> = [];
    const unsubscribe = subscribeActiveProject((id) => seen.push(id));
    await setActiveProject("omni");
    expect(getActiveProjectId()).toBe("omni");
    await setActiveProject(undefined);
    unsubscribe();
    expect(seen).toEqual(["omni", undefined]);
    expect(getActiveProjectId()).toBeUndefined();
  });
});
