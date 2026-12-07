// Генератор иконки Temporality Desktop: 1024×1024 PNG (мастер для `tauri icon`).
// Дизайн: скруглённый квадрат с вертикальным градиентом, белый циферблат
// (кольцо + часовая и минутная стрелки) — тема времени. Антиалиасинг: SDF.
const fs = require("fs");
const zlib = require("zlib");

const S = 1024;

function crc32(buf) {
  let t = [];
  for (let n = 0; n < 256; n++) {
    let c = n;
    for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
    t[n] = c >>> 0;
  }
  let c = 0xffffffff;
  for (const b of buf) c = t[(c ^ b) & 0xff] ^ (c >>> 8);
  return (c ^ 0xffffffff) >>> 0;
}

function chunk(type, data) {
  const len = Buffer.alloc(4);
  len.writeUInt32BE(data.length);
  const t = Buffer.from(type);
  const crc = Buffer.alloc(4);
  crc.writeUInt32BE(crc32(Buffer.concat([t, data])));
  return Buffer.concat([len, t, data, crc]);
}

// SDF скруглённого прямоугольника (центр cx,cy; полуразмеры hw,hh; радиус r).
function sdRoundRect(x, y, cx, cy, hw, hh, r) {
  const qx = Math.abs(x - cx) - (hw - r);
  const qy = Math.abs(y - cy) - (hh - r);
  const ax = Math.max(qx, 0);
  const ay = Math.max(qy, 0);
  return Math.sqrt(ax * ax + ay * ay) + Math.min(Math.max(qx, qy), 0) - r;
}

// SDF отрезка с толщиной w.
function sdSegment(x, y, ax, ay, bx, by, w) {
  const pax = x - ax;
  const pay = y - ay;
  const bax = bx - ax;
  const bay = by - ay;
  const h = Math.min(1, Math.max(0, (pax * bax + pay * bay) / (bax * bax + bay * bay)));
  const dx = pax - bax * h;
  const dy = pay - bay * h;
  return Math.sqrt(dx * dx + dy * dy) - w / 2;
}

function smoothstep(edge0, edge1, x) {
  const t = Math.min(1, Math.max(0, (x - edge0) / (edge1 - edge0)));
  return t * t * (3 - 2 * t);
}

const cx = S / 2;
const cy = S / 2;
// Градиент фона: от светло-синего (верх) к глубокому (низ).
const top = [0x5b, 0x7c, 0xfa];
const bottom = [0x2f, 0x43, 0xc9];

const rows = [];
for (let y = 0; y < S; y++) {
  const row = Buffer.alloc(1 + S * 4);
  for (let x = 0; x < S; x++) {
    const o = 1 + x * 4;
    // Фон-плашка
    const dRect = sdRoundRect(x + 0.5, y + 0.5, cx, cy, S * 0.46, S * 0.46, S * 0.22);
    const aRect = 1 - smoothstep(-1.5, 1.5, dRect);
    // Циферблат: кольцо
    const dx = x + 0.5 - cx;
    const dy = y + 0.5 - cy;
    const rad = Math.sqrt(dx * dx + dy * dy);
    const ring = Math.abs(rad - S * 0.285) - S * 0.032;
    const aRing = 1 - smoothstep(-1.5, 1.5, ring);
    // Стрелки: часовая (к 10) и минутная (к 2)
    const hourEnd = [cx - S * 0.115, cy - S * 0.115];
    const minEnd = [cx + S * 0.155, cy - S * 0.165];
    const aHour = 1 - smoothstep(-1.5, 1.5, sdSegment(x + 0.5, y + 0.5, cx, cy, hourEnd[0], hourEnd[1], S * 0.045));
    const aMin = 1 - smoothstep(-1.5, 1.5, sdSegment(x + 0.5, y + 0.5, cx, cy, minEnd[0], minEnd[1], S * 0.038));
    const aHand = 1 - smoothstep(-1.5, 1.5, Math.sqrt(dx * dx + dy * dy) - S * 0.036);

    const t = y / S;
    const br = top[0] + (bottom[0] - top[0]) * t;
    const bg = top[1] + (bottom[1] - top[1]) * t;
    const bb = top[2] + (bottom[2] - top[2]) * t;

    // Композиция: плашка → белый циферблат
    const white = Math.min(1, aRing + Math.max(aHour, aMin) + aHand);
    const r = br + (255 - br) * white;
    const g = bg + (255 - bg) * white;
    const b = bb + (255 - bb) * white;

    row[o] = Math.round(r);
    row[o + 1] = Math.round(g);
    row[o + 2] = Math.round(b);
    row[o + 3] = Math.round(255 * aRect);
  }
  rows.push(row);
}

const ihdr = Buffer.alloc(13);
ihdr.writeUInt32BE(S, 0);
ihdr.writeUInt32BE(S, 4);
ihdr[8] = 8;
ihdr[9] = 6;
const idat = zlib.deflateSync(Buffer.concat(rows), { level: 9 });
const png = Buffer.concat([
  Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]),
  chunk("IHDR", ihdr),
  chunk("IDAT", idat),
  chunk("IEND", Buffer.alloc(0)),
]);
fs.writeFileSync("src-tauri/icons/app-icon-1024.png", png);
console.log("icon written:", png.length, "bytes");
