/**
 * Подсветка синтаксиса блоков кода (P1 просмотрщик артефактов): highlight.js
 * токенизирует код, токены оформляются цветовыми токенами темы (markdown.css).
 */

import hljs from "highlight.js/lib/common";

/** Язык из className блока (```rust → language-rust); "" — неизвестен. */
export function languageFromClassName(className?: string): string {
  const match = /language-([\w#+.-]+)/.exec(className ?? "");
  return match?.[1]?.toLowerCase() ?? "";
}

const EXT_LANGUAGE: Record<string, string> = {
  rs: "rust",
  go: "go",
  ts: "typescript",
  tsx: "typescript",
  js: "javascript",
  jsx: "javascript",
  py: "python",
  sh: "bash",
  bash: "bash",
  json: "json",
  yaml: "yaml",
  yml: "yaml",
  toml: "ini",
  ini: "ini",
  sql: "sql",
  css: "css",
  html: "xml",
  xml: "xml",
  md: "markdown",
  markdown: "markdown",
  java: "java",
  c: "c",
  h: "c",
  cpp: "cpp",
  hpp: "cpp",
  swift: "swift",
  kt: "kotlin",
};

/** Язык по mime и имени файла (предпросмотр артефактов); "" — неизвестен. */
export function languageFromMime(mimeType: string | undefined, title: string): string {
  const mime = (mimeType ?? "").toLowerCase();
  if (mime === "application/json") return "json";
  if (mime === "text/markdown") return "markdown";
  const ext = title.toLowerCase().split(".").pop() ?? "";
  return EXT_LANGUAGE[ext] ?? "";
}

function escapeHtml(text: string): string {
  return text.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
}

/** HTML подсвеченного кода; неизвестный язык — экранированный текст без токенов. */
export function highlightCode(code: string, language: string): string {
  if (language !== "" && hljs.getLanguage(language) !== undefined) {
    return hljs.highlight(code, { language }).value;
  }
  return escapeHtml(code);
}
