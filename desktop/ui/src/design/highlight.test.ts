/**
 * Подсветка синтаксиса: выбор языка (фence-блок, mime, расширение файла) и
 * токенизация; неизвестный язык — экранированный текст без токенов.
 */

import { describe, expect, it } from "vitest";

import { highlightCode, languageFromClassName, languageFromMime } from "./highlight";

describe("languageFromClassName", () => {
  it("reads the fence language", () => {
    expect(languageFromClassName("language-rust")).toBe("rust");
    expect(languageFromClassName("language-TypeScript")).toBe("typescript");
    expect(languageFromClassName(undefined)).toBe("");
    expect(languageFromClassName("hljs")).toBe("");
  });
});

describe("languageFromMime", () => {
  it("maps json and markdown mimes", () => {
    expect(languageFromMime("application/json", "data")).toBe("json");
    expect(languageFromMime("text/markdown", "doc")).toBe("markdown");
  });

  it("falls back to the file extension", () => {
    expect(languageFromMime("text/plain", "main.rs")).toBe("rust");
    expect(languageFromMime("application/octet-stream-base64", "photo.png")).toBe("");
    expect(languageFromMime(undefined, "notes")).toBe("");
  });
});

describe("highlightCode", () => {
  it("wraps known tokens into hljs spans", () => {
    const html = highlightCode("fn main() {}", "rust");
    expect(html).toContain("hljs-keyword");
    expect(html).toContain("main");
  });

  it("escapes unknown languages instead of failing", () => {
    const html = highlightCode("a < b && c > d", "неизвестный");
    expect(html).not.toContain("<");
    expect(html).not.toContain("hljs-");
    expect(html).toBe("a &" + "lt; b &" + "amp;&" + "amp; c &" + "gt; d");
  });

  it("never emits raw tags from the code itself", () => {
    const html = highlightCode("<script>alert(1)</script>", "html");
    expect(html).not.toContain("<script>");
  });
});
