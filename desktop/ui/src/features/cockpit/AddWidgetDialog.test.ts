import { describe, expect, it } from "vitest";

import { approvedPermissions, buildWidget } from "./AddWidgetDialog";
import { catalogEntry } from "./catalog";

describe("widget install consent (§12.4)", () => {
  it("grants only permissions the user consented to", () => {
    const entry = catalogEntry("ext_team_load")!;
    const approved = approvedPermissions(entry, { "ext_team_load:metrics:compute": true });
    expect(approved).toEqual(["metrics:compute"]);
    const widget = buildWidget(entry, [], 60, approved);
    expect(widget.granted_capabilities).toEqual(["metrics:compute"]);
    expect(widget.kind).toBe("ext_team_load");
    expect(widget.refresh_seconds).toBe(60);
  });

  it("grants nothing without explicit consent", () => {
    const entry = catalogEntry("ext_team_load")!;
    expect(approvedPermissions(entry, {})).toEqual([]);
    expect(buildWidget(entry, [], 60, []).granted_capabilities).toEqual([]);
  });

  it("ignores consent for permissions of other widgets", () => {
    const entry = catalogEntry("ext_team_load")!;
    const approved = approvedPermissions(entry, { "ext_workload_pulse:metrics:compute": true });
    expect(approved).toEqual([]);
    expect(buildWidget(entry, [], 15, approved).granted_capabilities).toEqual([]);
  });
});
