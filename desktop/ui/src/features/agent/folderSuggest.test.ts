import { describe, expect, it } from "vitest";

import type { FolderCompletion } from "../../api/types";
import { folderOptionsFromCompletion, folderQueryOf, insertionCompletes } from "./folderSuggest";

const completion: FolderCompletion = {
  base: "~/Projects",
  current: {
    path: "/Users/dev/Projects/temporality",
    display: "~/Projects/temporality",
    name: "temporality",
    is_git: true,
  },
  candidates: [
    { path: "/Users/dev/Projects/infra", display: "~/Projects/infra", name: "infra", is_git: false },
    { path: "/Users/dev/Projects/temporality", display: "~/Projects/temporality", name: "temporality", is_git: true },
  ],
};

const labels = { choose: (display: string) => `Выбрать ${display}`, hint: "рабочая папка" };

describe("folderQueryOf", () => {
  it("узнаёт путь в токене @folder:", () => {
    expect(folderQueryOf("folder:")).toBe("");
    expect(folderQueryOf("folder:~/Pro")).toBe("~/Pro");
    expect(folderQueryOf("folder:/Users/dev/x")).toBe("/Users/dev/x");
    expect(folderQueryOf("FOLDER:Projects")).toBe("Projects");
  });

  it("не путает с обычными упоминаниями", () => {
    expect(folderQueryOf("отч")).toBeNull();
    expect(folderQueryOf("artifact:art-1")).toBeNull();
    expect(folderQueryOf("")).toBeNull();
    // `@folder` без двоеточия — каркас вида: путь пустой, домашний каталог.
    expect(folderQueryOf("folder")).toBe("");
  });
});

describe("folderOptionsFromCompletion", () => {
  it("первая строка — выбрать набранное, дальше подкаталоги", () => {
    const options = folderOptionsFromCompletion(completion, labels);
    expect(options).toHaveLength(3);
    expect(options[0]!.label).toBe("Выбрать ~/Projects/temporality");
    expect(options[0]!.insert).toBe("@folder:~/Projects/temporality ");
    // Подкаталог углубляет путь, а не заканчивает выбор.
    expect(options[1]!.label).toBe("infra");
    expect(options[1]!.insert).toBe("@folder:~/Projects/infra/");
    expect(options[2]!.sub).toContain("git");
  });

  it("без существующего набранного пути строки выбора нет", () => {
    const options = folderOptionsFromCompletion({ ...completion, current: null }, labels);
    expect(options.map((option) => option.label)).toEqual(["infra", "temporality"]);
  });

  it("пустой ответ не даёт строк", () => {
    expect(folderOptionsFromCompletion({ base: "~", current: null, candidates: [] }, labels)).toEqual([]);
  });

  it("выбор каталога не заканчивает дополнение, а строка «выбрать» заканчивает", () => {
    const options = folderOptionsFromCompletion(completion, labels);
    expect(insertionCompletes(options[0]!.insert!)).toBe(true);
    expect(insertionCompletes(options[1]!.insert!)).toBe(false);
  });
});
