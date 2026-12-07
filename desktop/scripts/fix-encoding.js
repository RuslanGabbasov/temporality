// Чистка типографики во всём desktop/: декодирует числовые HTML-сущности
// (&#NNN; / &#xNN;) и восстанавливает U+FFFD по контексту (§ – — «» · … •).
// Порча возникает при записи файлов через часть инструментов; скрипт
// идемпотентен и безопасно запускать повторно.
const fs = require("fs");
const path = require("path");

function walk(dir, out) {
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) {
      if (!["node_modules", "target", "dist", ".git"].includes(e.name)) walk(p, out);
    } else if (/\.(rs|tsx?|css|html|md|json)$/.test(e.name)) out.push(p);
  }
  return out;
}

const DASH = String.fromCodePoint(0x2014); // —
const EN = String.fromCodePoint(0x2013);   // –
const ELL = String.fromCodePoint(0x2026);  // …
const LQ = String.fromCodePoint(0xab);     // «
const RQ = String.fromCodePoint(0xbb);     // »
const MID = String.fromCodePoint(0xb7);    // ·
const BUL = String.fromCodePoint(0x2022);  // •

function decodeEntities(src) {
  return src
    .replace(/&#x([0-9a-fA-F]+);/g, (_, h) => String.fromCodePoint(parseInt(h, 16)))
    .replace(/&#([0-9]+);/g, (_, d) => String.fromCodePoint(parseInt(d, 10)));
}

function fixReplacements(src) {
  return src
    .replace(/\}\s\uFFFD\s\$\{/g, "} " + EN + " ${")
    .replace(/" \uFFFD "/g, '" ' + MID + ' "')
    .replace(/\uFFFD+$/gm, ELL)
    .replace(/"\uFFFD+"/g, '"' + DASH + '"')
    .replace(/(?<=[a-z\u0430-\u044F])\uFFFD(?=[ (,)])/g, RQ)
    .replace(/\uFFFD(?=[A-Za-z\u0410-\u042F${"])/g, LQ)
    .replace(/\uFFFD (?=[\u0430-\u044F{])/g, DASH + " ")
    .replace(/\uFFFD (?=[a-z])/g, MID + " ")
    .replace(/\uFFFD+(?=[<."'`])/g, ELL)
    .replace(/\uFFFD/g, DASH);
}

const root = process.argv[2] || ".";
let files = 0;
let entities = 0;
let broken = 0;
const leftovers = [];
for (const f of walk(root, [])) {
  const src = fs.readFileSync(f, "utf8");
  const entCount = (src.match(/&#\d+;|&#x[0-9a-fA-F]+;/g) || []).length;
  const fffdCount = (src.match(/\uFFFD/g) || []).length;
  if (entCount + fffdCount === 0) continue;
  let out = decodeEntities(src);
  entities += entCount;
  broken += fffdCount;
  out = fixReplacements(out);
  fs.writeFileSync(f, out);
  files++;
  if (out.includes("\uFFFD")) leftovers.push(f);
}
console.log("files:", files, "entities decoded:", entities, "broken restored:", broken);
if (leftovers.length) console.log("LEFTOVER:", leftovers.join(", "));
