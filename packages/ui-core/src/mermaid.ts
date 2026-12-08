/**
 * Mermaid-диаграммы (§6.2 плана UX): восстановление диаграмм, которые модели
 * отрисовывают с мелкими синтаксическими огрехами. Общая логика web + desktop
 * (перенесена из debugger/src/MermaidDiagram.tsx — эталон поведения); тема и
 * рендеринг остаются в приложениях (их дизайн-токены).
 */

/** Repair the attribute-list shortcuts models love in erDiagram bodies:
 *  several attribute names sharing one type on a line (`string a b c`) and
 *  `;`-joined attributes (`ER { string a b; int c }`). Mermaid wants one
 *  `type name` per line. Quote-aware; lines carrying key markers (PK/FK/UK)
 *  or a quoted comment are left alone, so a valid diagram passes through
 *  unchanged. The result is parse-checked before rendering anyway — on any
 *  doubt the original degrades to <pre>. */
export function normalizeErDiagram(chart: string): string {
  if (!chart.trimStart().startsWith("erDiagram")) return chart;
  const out: string[] = [];
  let depth = 0;
  for (const line of chart.split("\n")) {
    if (depth === 0) {
      const open = line.indexOf("{");
      if (open === -1) { out.push(line); continue; }
      // Crow's-foot relationship lines (`A ||--o{ B : label`) carry a brace
      // in the notation itself — everything before it is relationship
      // syntax (`--`/`..`), never an entity name.
      const head = line.slice(0, open);
      if (head.includes("--") || head.includes("..")) { out.push(line); continue; }
      out.push(line.slice(0, open + 1));
      depth = 1;
      const rest = line.slice(open + 1);
      const close = rest.lastIndexOf("}");
      if (close !== -1) {
        pushExpanded(out, rest.slice(0, close));
        out.push("}");
        const tail = rest.slice(close + 1);
        if (tail.trim()) out.push(tail);
        depth = 0;
      } else if (rest.trim()) {
        pushExpanded(out, rest);
      }
      continue;
    }
    const close = line.indexOf("}");
    if (close === -1) { pushExpanded(out, line); continue; }
    const indent = line.slice(0, line.length - line.trimStart().length);
    const before = line.slice(0, close);
    if (before.trim()) pushExpanded(out, before);
    out.push(`${indent}}`);
    depth = 0;
    const tail = line.slice(close + 1);
    if (tail.trim()) out.push(tail);
  }
  return out.join("\n");
}

/** Split one entity-body chunk into attribute lines: `;`-separated pieces,
 *  each expanded when it packs several names onto one shared type. Original
 *  indentation carries over, so valid charts round-trip byte-identical. */
function pushExpanded(out: string[], chunk: string): void {
  for (const piece of splitQuoted(chunk, ";")) {
    if (!piece.trim()) continue;
    const indent = piece.slice(0, piece.length - piece.trimStart().length);
    const tokens = tokenize(piece);
    if (tokens.length <= 2) { out.push(indent + piece.trim()); continue; }
    // `type name PK "comment"` is a valid line — key markers and quoted
    // comments make expansion wrong, so only bare name lists expand.
    const decorated = tokens.slice(2).some((tok) => tok.startsWith('"') || ["PK", "FK", "UK"].includes(tok));
    if (decorated) { out.push(indent + piece.trim()); continue; }
    for (const name of tokens.slice(1)) out.push(`${indent}${tokens[0]} ${name}`);
  }
}

/** Whitespace tokenizer that keeps double-quoted spans (comments) whole. */
function tokenize(text: string): string[] {
  const tokens: string[] = [];
  let current = "";
  let inQuote = false;
  for (const ch of text.trim()) {
    if (ch === '"') { inQuote = !inQuote; current += ch; continue; }
    if (ch === " " && !inQuote) {
      if (current) { tokens.push(current); current = ""; }
      continue;
    }
    current += ch;
  }
  if (current) tokens.push(current);
  return tokens;
}

/** Split on a separator that is ignored inside double-quoted spans. */
function splitQuoted(text: string, sep: string): string[] {
  const parts: string[] = [];
  let current = "";
  let inQuote = false;
  for (const ch of text) {
    if (ch === '"') inQuote = !inQuote;
    if (ch === sep && !inQuote) { parts.push(current); current = ""; continue; }
    current += ch;
  }
  parts.push(current);
  return parts;
}

/** Node ids the flowchart lexer RESERVES (probed against mermaid 11.17):
 *  a bare `graph`/`end`/`style`… in id position lexes as its keyword token
 *  («got 'GRAPH'») and the whole chart fails — models name nodes `graph`
 *  all the time. Renamed to `<id>_` on the second parse attempt only. */
const FLOWCHART_RESERVED = new Set(["graph", "flowchart", "subgraph", "end", "style", "linkStyle", "classDef", "class", "click"]);

/** Line-leading keywords followed by whitespace open a STATEMENT
 *  (`subgraph s`, `style A fill:…`, `class A foo`) — the keyword itself must
 *  survive; the same word in id position gets renamed. */
const FLOWCHART_STATEMENTS = new Set(["subgraph", "style", "linkStyle", "classDef", "class", "click", "end"]);

/** Rename reserved words used as flowchart node ids so a model naming a
 *  node `graph` still renders. Only words OUTSIDE quotes, brackets (label
 *  text parses fine there), `|edge labels|` and `%%` comments are touched;
 *  the diagram-type line (`flowchart TB` / legacy `graph TB`) and bare `end`
 *  subgraph terminators are preserved. Callers run this only AFTER a parse
 *  failure — a valid chart is never rewritten. */
export function repairFlowchartIds(chart: string): string {
  const lines = chart.split("\n");
  if (!/^(flowchart|graph)\b/.test((lines[0] ?? "").trimStart())) return chart;
  return lines.map((line, index) => (index === 0 ? line : repairFlowchartLine(line))).join("\n");
}

function repairFlowchartLine(line: string): string {
  // The subgraph terminator — never an id, whatever follows on the line.
  if (line.trim() === "end") return line;
  const isWord = (ch: string | undefined) => !!ch && /[A-Za-z0-9_]/.test(ch);
  const shapeOpeners = new Set(["[", "{", "("]);
  let out = "";
  let depth = 0;
  let i = 0;
  while (i < line.length) {
    const ch = line[i]!;
    if (ch === '"') {
      const close = line.indexOf('"', i + 1);
      const end = close === -1 ? line.length : close + 1;
      out += line.slice(i, end);
      i = end;
      continue;
    }
    if (ch === "%" && line[i + 1] === "%") { out += line.slice(i); break; }
    if (ch === "|") {
      const close = line.indexOf("|", i + 1);
      const end = close === -1 ? line.length : close + 1;
      out += line.slice(i, end);
      i = end;
      continue;
    }
    if (ch === "[" || ch === "{" || ch === "(") { depth++; out += ch; i++; continue; }
    if (ch === "]" || ch === "}" || ch === ")") { depth = Math.max(0, depth - 1); out += ch; i++; continue; }
    if (isWord(ch)) {
      const start = i;
      while (i < line.length && isWord(line[i])) i++;
      const word = line.slice(start, i);
      const lineLead = out.trim() === "";
      const next = line[i];
      // A statement keyword at line start survives unless it carries a node
      // shape right away (`style["x"]` is an id, `style A …` is a statement).
      const statement = lineLead && FLOWCHART_STATEMENTS.has(word) && !(next && shapeOpeners.has(next));
      out += depth === 0 && FLOWCHART_RESERVED.has(word) && !statement ? `${word}_` : word;
      continue;
    }
    out += ch;
    i++;
  }
  return out;
}

/** Picks a readable label color for text ON a brand fill — the same
 *  luminance rule as the on-color helpers of the design system: yellow
 *  bands get dark text, blue/purple bands get light text. */
export function readableOnFill(fill: string): string {
  const m = fill.trim().match(/^#([0-9a-fA-F]{6})$/);
  if (!m) return "#FBF8F2";
  const n = parseInt(m[1]!, 16);
  const linear = (v: number) => {
    const s = v / 255;
    return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
  };
  const luminance = 0.2126 * linear((n >> 16) & 255) + 0.7152 * linear((n >> 8) & 255) + 0.0722 * linear(n & 255);
  return luminance > 0.45 ? "#14201D" : "#FBF8F2";
}
