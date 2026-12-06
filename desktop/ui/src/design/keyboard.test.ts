import { describe, expect, it } from "vitest";

import { isEditableTarget, matchHotkey, moveSelection, navKeyOf, parseHotkey } from "./keyboard";
import type { HotkeyEventLike } from "./keyboard";

function ev(partial: Partial<HotkeyEventLike> & { key: string }): HotkeyEventLike {
  return { metaKey: false, ctrlKey: false, shiftKey: false, altKey: false, ...partial };
}

describe("parseHotkey", () => {
  it("parses plain keys", () => {
    expect(parseHotkey("escape")).toEqual({ key: "escape", mod: false, meta: false, ctrl: false, shift: false, alt: false });
  });

  it("parses mod and explicit modifiers", () => {
    expect(parseHotkey("mod+k")).toMatchObject({ key: "k", mod: true });
    expect(parseHotkey("shift+mod+enter")).toMatchObject({ key: "enter", mod: true, shift: true });
    expect(parseHotkey("alt+cmd+p")).toMatchObject({ key: "p", alt: true, meta: true });
  });
});

describe("matchHotkey", () => {
  it("matches mod+k with meta or ctrl", () => {
    expect(matchHotkey(ev({ key: "k", metaKey: true }), "mod+k")).toBe(true);
    expect(matchHotkey(ev({ key: "K", ctrlKey: true }), "mod+k")).toBe(true);
    expect(matchHotkey(ev({ key: "k" }), "mod+k")).toBe(false);
  });

  it("requires exact modifiers", () => {
    expect(matchHotkey(ev({ key: "enter", shiftKey: true, metaKey: true }), "shift+mod+enter")).toBe(true);
    expect(matchHotkey(ev({ key: "enter", metaKey: true }), "shift+mod+enter")).toBe(false);
  });

  it("does not match plain hotkey when ctrl is held", () => {
    expect(matchHotkey(ev({ key: "escape", ctrlKey: true }), "escape")).toBe(false);
    expect(matchHotkey(ev({ key: "Escape" }), "escape")).toBe(true);
  });
});

describe("navKeyOf", () => {
  it("maps arrows and home/end", () => {
    expect(navKeyOf("ArrowUp")).toBe("up");
    expect(navKeyOf("ArrowDown")).toBe("down");
    expect(navKeyOf("Home")).toBe("home");
    expect(navKeyOf("a")).toBeNull();
  });
});

describe("moveSelection", () => {
  it("clamps at edges by default", () => {
    expect(moveSelection(0, 3, "up")).toBe(0);
    expect(moveSelection(2, 3, "down")).toBe(2);
    expect(moveSelection(1, 3, "down")).toBe(2);
  });

  it("wraps when requested", () => {
    expect(moveSelection(0, 3, "up", true)).toBe(2);
    expect(moveSelection(2, 3, "down", true)).toBe(0);
  });

  it("supports home/end and empty lists", () => {
    expect(moveSelection(1, 3, "home")).toBe(0);
    expect(moveSelection(1, 3, "end")).toBe(2);
    expect(moveSelection(0, 0, "down")).toBe(0);
  });
});

describe("isEditableTarget", () => {
  it("detects inputs and contenteditable", () => {
    expect(isEditableTarget({ tagName: "INPUT" })).toBe(true);
    expect(isEditableTarget({ tagName: "textarea" })).toBe(true);
    expect(isEditableTarget({ tagName: "DIV", isContentEditable: true })).toBe(true);
    expect(isEditableTarget({ tagName: "DIV" })).toBe(false);
    expect(isEditableTarget(null)).toBe(false);
  });
});
