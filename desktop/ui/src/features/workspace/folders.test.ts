/**
 * Папки, названные в разговоре (§4.2, §7.1 ТЗ next-ux-refactoring2):
 * «именно в чате я могу если нужно указать папку, в которой агенту работать, и
 * после этого она появляется в списке папок сессии».
 */

import { describe, expect, it } from "vitest";

import { extractFolders, sameFolder } from "./folders";

describe("папки из текста разговора", () => {
  it("находит названные каталоги в порядке упоминания", () => {
    expect(extractFolders("Посмотри код в @folder:~/Projects/frontend и @folder:/tmp/other")).toEqual([
      "~/Projects/frontend",
      "/tmp/other",
    ]);
  });

  it("понимает путь в кавычках и убирает завершающий слеш", () => {
    expect(extractFolders('работай в @folder:"~/My Projects/app/"')).toEqual(["~/My Projects/app"]);
  });

  it("не повторяет один и тот же каталог дважды", () => {
    expect(extractFolders("@folder:~/app и ещё раз @folder:~/app/")).toEqual(["~/app"]);
  });

  it("текст без упоминаний не даёт каталогов", () => {
    expect(extractFolders("просто посмотри тесты")).toEqual([]);
    expect(extractFolders("@folder:")).toEqual([]);
  });

  it("сравнение каталогов не зависит от завершающего слеша", () => {
    expect(sameFolder("~/app/", "~/app")).toBe(true);
    expect(sameFolder("~/app", "~/other")).toBe(false);
  });
});
