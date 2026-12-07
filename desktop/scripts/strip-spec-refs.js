// Удаление ссылок на параграфы ТЗ («(§4.4)», «§12.4») из пользовательских
// строк: словари i18n + инлайн-строки компонентов (не тесты, не комментарии).
const fs = require("fs");
const path = require("path");

function walk(dir, out) {
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) walk(p, out);
    else if (/\.(ts|tsx)$/.test(e.name) && !/\.test\.(ts|tsx)$/.test(e.name)) out.push(p);
  }
  return out;
}

function clean(text) {
  return text
    .replace(/\s*\(§[^)]*\)/g, "")
    .replace(/\s*§\d+(?:\.\d+)?/g, "")
    .replace(/[ \t]{2,}/g, " ")
    .replace(/\s+([,.;:!?])/g, "$1");
}

let files = 0;
let hits = 0;
for (const f of walk("ui/src", [])) {
  const src = fs.readFileSync(f, "utf8");
  const out = src
    .split("\n")
    .map((line) => {
      const trimmed = line.trimStart();
      if (trimmed.startsWith("//") || trimmed.startsWith("*") || trimmed.startsWith("/*")) {
        return line;
      }
      if (!line.includes("§")) return line;
      hits++;
      return clean(line);
    })
    .join("\n");
  if (out !== src) {
    fs.writeFileSync(f, out);
    files++;
  }
}
console.log("files:", files, "lines cleaned:", hits);
