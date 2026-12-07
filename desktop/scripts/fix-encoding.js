// Одноразовый фикс типографских символов в ui/src: U+FFFD (порча при записи
// через shell-инструменты) восстанавливается по контексту: § — – «» · …
const fs = require("fs");
const path = require("path");

function walk(dir, out) {
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) walk(p, out);
    else if (/\.(tsx?|css|html)$/.test(e.name)) out.push(p);
  }
  return out;
}

const DASH = String.fromCodePoint(0x2014);
const EN = String.fromCodePoint(0x2013);
const ELL = String.fromCodePoint(0x2026);
const LQ = String.fromCodePoint(0xab);
const RQ = String.fromCodePoint(0xbb);
const MID = String.fromCodePoint(0xb7);

for (const f of walk("ui/src", [])) {
  let src = fs.readFileSync(f, "utf8");
  if (!src.includes("\uFFFD")) continue;
  src = src
    .replace(/\}\s\uFFFD\s\$\{/g, "} " + EN + " ${")
    .replace(/" \uFFFD "/g, '" ' + MID + ' "')
    .replace(/\uFFFD+$/gm, ELL)
    .replace(/"\uFFFD+"/g, '"' + DASH + '"')
    .replace(/(?<=[a-z\u0430-\u044F])\uFFFD(?=[ (,)])/g, RQ)
    .replace(/\uFFFD(?=[A-Za-z\u0410-\u042F${"])/g, LQ)
    .replace(/\uFFFD (?=[\u0430-\u044F{])/g, DASH + " ")
    .replace(/\uFFFD (?=[a-z])/g, MID + " ")
    .replace(/\uFFFD+(?=[<."'`])/g, ELL);
  fs.writeFileSync(f, src);
}

let rest = 0;
for (const f of walk("ui/src", [])) {
  const src = fs.readFileSync(f, "utf8");
  if (!src.includes("\uFFFD")) continue;
  src.split("\n").forEach((l, i) => {
    if (l.includes("\uFFFD")) {
      rest++;
      console.log(f + ":" + (i + 1), JSON.stringify(l.trim().slice(0, 90)));
    }
  });
}
console.log("rest:", rest);
