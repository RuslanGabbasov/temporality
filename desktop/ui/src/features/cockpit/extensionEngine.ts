/**
 * ExtensionEngine (клиентское зеркало `crates/ext-runtime/src/expr.rs`):
 * детерминированные выражения, условия и агрегации для рендера виджетов-
 * расширений (config → computed state, §11.4).
 *
 * Семантика совпадает с Rust-движком: карта выражений `{"key": expr, ...}`
 * вычисляется в порядке ключей, каждое выражение видит входные данные и ранее
 * вычисленные ключи. Сетевых/файловых функций в языке нет.
 */

export type JsonValue = null | boolean | number | string | JsonValue[] | { [key: string]: JsonValue };

export interface ExtensionManifestView {
  id: string;
  version: string;
  description: string;
  requested_permissions: string[];
  resource_limits: { max_memory_bytes: number; max_cpu_time_ms: number };
  enabled?: boolean;
}

/** Конфигурация виджета-расширения в `WidgetSpec.config`. */
export interface ExtensionWidgetConfig {
  manifest: ExtensionManifestView;
  engine: "expr" | "rune";
  script: string;
}

export class ExtensionScriptError extends Error {}

// --- Лексер ------------------------------------------------------------------

type Token =
  | { kind: "number"; value: number }
  | { kind: "string"; value: string }
  | { kind: "ident"; value: string }
  | { kind: "keyword"; value: "true" | "false" | "null" }
  | { kind: "punct"; value: string };

const PUNCT = ["==", "!=", "<=", ">=", "&&", "||", "(", ")", "[", "]", "{", "}", ",", ".", "?", ":", "+", "-", "*", "/", "%", "!", "<", ">"];

function tokenize(source: string): Token[] {
  const tokens: Token[] = [];
  let i = 0;
  while (i < source.length) {
    const c = source[i];
    if (/\s/.test(c)) {
      i += 1;
      continue;
    }
    if (c === "'" || c === '"') {
      let text = "";
      i += 1;
      while (i < source.length && source[i] !== c) {
        if (source[i] === "\\") {
          i += 1;
          const escaped = source[i];
          text += escaped === "n" ? "\n" : escaped === "t" ? "\t" : escaped ?? "";
        } else {
          text += source[i];
        }
        i += 1;
      }
      if (i >= source.length) throw new ExtensionScriptError("unterminated string");
      i += 1;
      tokens.push({ kind: "string", value: text });
      continue;
    }
    if (/[0-9]/.test(c)) {
      let text = "";
      while (i < source.length && /[0-9.]/.test(source[i])) {
        text += source[i];
        i += 1;
      }
      const value = Number(text);
      if (Number.isNaN(value)) throw new ExtensionScriptError(`invalid number: ${text}`);
      tokens.push({ kind: "number", value });
      continue;
    }
    if (/[A-Za-z_]/.test(c)) {
      let text = "";
      while (i < source.length && /[A-Za-z0-9_]/.test(source[i])) {
        text += source[i];
        i += 1;
      }
      if (text === "true" || text === "false" || text === "null") {
        tokens.push({ kind: "keyword", value: text });
      } else {
        tokens.push({ kind: "ident", value: text });
      }
      continue;
    }
    const punct = PUNCT.find((p) => source.startsWith(p, i));
    if (punct === undefined) throw new ExtensionScriptError(`unexpected character: ${c}`);
    tokens.push({ kind: "punct", value: punct });
    i += punct.length;
  }
  return tokens;
}

// --- Синтаксическое дерево ---------------------------------------------------

type Expr =
  | { kind: "literal"; value: JsonValue }
  | { kind: "var"; name: string }
  | { kind: "field"; target: Expr; field: string }
  | { kind: "index"; target: Expr; index: Expr }
  | { kind: "neg"; inner: Expr }
  | { kind: "not"; inner: Expr }
  | { kind: "binary"; op: string; left: Expr; right: Expr }
  | { kind: "ternary"; condition: Expr; then: Expr; otherwise: Expr }
  | { kind: "call"; name: string; args: Expr[] };

class Parser {
  private pos = 0;

  constructor(private readonly tokens: Token[]) {}

  peek(): Token | undefined {
    return this.tokens[this.pos];
  }

  next(): Token {
    const token = this.tokens[this.pos];
    if (token === undefined) throw new ExtensionScriptError("unexpected end of expression");
    this.pos += 1;
    return token;
  }

  expect(value: string): void {
    const token = this.next();
    if (token.kind !== "punct" || token.value !== value) {
      throw new ExtensionScriptError(`expected '${value}', got ${JSON.stringify(token)}`);
    }
  }

  atEnd(): boolean {
    return this.pos >= this.tokens.length;
  }

  parseExpr(): Expr {
    const condition = this.parseOr();
    const token = this.peek();
    if (token !== undefined && token.kind === "punct" && token.value === "?") {
      this.next();
      const then = this.parseExpr();
      this.expect(":");
      const otherwise = this.parseExpr();
      return { kind: "ternary", condition, then, otherwise };
    }
    return condition;
  }

  private parseOr(): Expr {
    let left = this.parseAnd();
    while (this.matchPunct("||")) {
      left = { kind: "binary", op: "||", left, right: this.parseAnd() };
    }
    return left;
  }

  private parseAnd(): Expr {
    let left = this.parseCmp();
    while (this.matchPunct("&&")) {
      left = { kind: "binary", op: "&&", left, right: this.parseCmp() };
    }
    return left;
  }

  private parseCmp(): Expr {
    let left = this.parseAdd();
    for (;;) {
      const token = this.peek();
      if (
        token === undefined ||
        token.kind !== "punct" ||
        !["==", "!=", "<", "<=", ">", ">="].includes(token.value)
      ) {
        break;
      }
      this.next();
      left = { kind: "binary", op: token.value, left, right: this.parseAdd() };
    }
    return left;
  }

  private parseAdd(): Expr {
    let left = this.parseMul();
    for (;;) {
      const token = this.peek();
      if (token === undefined || token.kind !== "punct" || (token.value !== "+" && token.value !== "-")) {
        break;
      }
      this.next();
      left = { kind: "binary", op: token.value, left, right: this.parseMul() };
    }
    return left;
  }

  private parseMul(): Expr {
    let left = this.parseUnary();
    for (;;) {
      const token = this.peek();
      if (
        token === undefined ||
        token.kind !== "punct" ||
        !["*", "/", "%"].includes(token.value)
      ) {
        break;
      }
      this.next();
      left = { kind: "binary", op: token.value, left, right: this.parseUnary() };
    }
    return left;
  }

  private parseUnary(): Expr {
    const token = this.peek();
    if (token !== undefined && token.kind === "punct" && token.value === "-") {
      this.next();
      return { kind: "neg", inner: this.parseUnary() };
    }
    if (token !== undefined && token.kind === "punct" && token.value === "!") {
      this.next();
      return { kind: "not", inner: this.parseUnary() };
    }
    return this.parsePrimary();
  }

  private parsePrimary(): Expr {
    let expr = this.parseAtom();
    for (;;) {
      const token = this.peek();
      if (token !== undefined && token.kind === "punct" && token.value === ".") {
        this.next();
        const field = this.next();
        if (field.kind !== "ident") {
          throw new ExtensionScriptError("expected field name after '.'");
        }
        expr = { kind: "field", target: expr, field: field.value };
      } else if (token !== undefined && token.kind === "punct" && token.value === "[") {
        this.next();
        const index = this.parseExpr();
        this.expect("]");
        expr = { kind: "index", target: expr, index };
      } else {
        break;
      }
    }
    return expr;
  }

  private parseAtom(): Expr {
    const token = this.next();
    if (token.kind === "number") return { kind: "literal", value: token.value };
    if (token.kind === "string") return { kind: "literal", value: token.value };
    if (token.kind === "keyword") {
      return { kind: "literal", value: token.value === "true" ? true : token.value === "false" ? false : null };
    }
    if (token.kind === "punct" && token.value === "(") {
      const inner = this.parseExpr();
      this.expect(")");
      return inner;
    }
    if (token.kind === "ident") {
      const next = this.peek();
      if (next !== undefined && next.kind === "punct" && next.value === "(") {
        this.next();
        const args: Expr[] = [];
        const closing = this.peek();
        if (!(closing !== undefined && closing.kind === "punct" && closing.value === ")")) {
          for (;;) {
            args.push(this.parseExpr());
            if (this.matchPunct(",")) continue;
            break;
          }
        }
        this.expect(")");
        return { kind: "call", name: token.value, args };
      }
      return { kind: "var", name: token.value };
    }
    throw new ExtensionScriptError(`unexpected token: ${JSON.stringify(token)}`);
  }

  private matchPunct(value: string): boolean {
    const token = this.peek();
    if (token !== undefined && token.kind === "punct" && token.value === value) {
      this.next();
      return true;
    }
    return false;
  }
}

function parseExpression(source: string): Expr {
  const tokens = tokenize(source);
  if (tokens.length === 0) throw new ExtensionScriptError("empty expression");
  const parser = new Parser(tokens);
  const expr = parser.parseExpr();
  if (!parser.atEnd()) throw new ExtensionScriptError("trailing tokens after expression");
  return expr;
}

export type Program =
  | { kind: "single"; expr: Expr }
  | { kind: "map"; entries: [string, Expr][] };

export function parseProgram(source: string): Program {
  const trimmed = source.trim();
  if (trimmed.startsWith("{")) {
    const tokens = tokenize(trimmed);
    const parser = new Parser(tokens);
    parser.expect("{");
    const entries: [string, Expr][] = [];
    const first = parser.peek();
    if (first !== undefined && first.kind === "punct" && first.value === "}") {
      parser.next();
      return { kind: "map", entries };
    }
    for (;;) {
      const key = parser.next();
      if (key.kind !== "string") throw new ExtensionScriptError("map key must be a string");
      parser.expect(":");
      entries.push([key.value, parser.parseExpr()]);
      const token = parser.next();
      if (token.kind === "punct" && token.value === ",") {
        const closing = parser.peek();
        if (closing !== undefined && closing.kind === "punct" && closing.value === "}") {
          parser.next();
          break;
        }
        continue;
      }
      if (token.kind === "punct" && token.value === "}") break;
      throw new ExtensionScriptError("expected ',' or '}' in map");
    }
    if (!parser.atEnd()) throw new ExtensionScriptError("trailing tokens after map");
    return { kind: "map", entries };
  }
  return { kind: "single", expr: parseExpression(trimmed) };
}

// --- Вычисление --------------------------------------------------------------

function asNumber(value: JsonValue, context: string): number {
  if (typeof value === "number") return value;
  throw new ExtensionScriptError(`${context} requires a number`);
}

function truthy(value: JsonValue): boolean {
  return value !== null && value !== false;
}

function fieldPath(root: JsonValue, path: string): JsonValue {
  let current: JsonValue = root;
  for (const part of path.split(".")) {
    if (current !== null && typeof current === "object" && !Array.isArray(current) && part in current) {
      current = (current as Record<string, JsonValue>)[part];
    } else {
      return null;
    }
  }
  return current;
}

function compare(left: JsonValue, right: JsonValue): number {
  if (typeof left === "string" && typeof right === "string") {
    return left < right ? -1 : left > right ? 1 : 0;
  }
  const a = asNumber(left, "comparison");
  const b = asNumber(right, "comparison");
  return a < b ? -1 : a > b ? 1 : 0;
}

function valuesEqual(left: JsonValue, right: JsonValue): boolean {
  return JSON.stringify(left) === JSON.stringify(right);
}

type Scope = Map<string, JsonValue>;

function evaluate(expr: Expr, scope: Scope): JsonValue {
  switch (expr.kind) {
    case "literal":
      return expr.value;
    case "var": {
      if (!scope.has(expr.name)) throw new ExtensionScriptError(`unknown identifier: ${expr.name}`);
      return scope.get(expr.name) as JsonValue;
    }
    case "field": {
      const target = evaluate(expr.target, scope);
      if (target !== null && typeof target === "object" && !Array.isArray(target)) {
        const value = (target as Record<string, JsonValue>)[expr.field];
        return value === undefined ? null : value;
      }
      return null;
    }
    case "index": {
      const target = evaluate(expr.target, scope);
      const index = evaluate(expr.index, scope);
      if (typeof index === "string") {
        if (target !== null && typeof target === "object" && !Array.isArray(target)) {
          const value = (target as Record<string, JsonValue>)[index];
          return value === undefined ? null : value;
        }
        return null;
      }
      if (typeof index === "number" && Array.isArray(target)) {
        return target[Math.trunc(index)] ?? null;
      }
      throw new ExtensionScriptError("index must be a string or integer");
    }
    case "neg":
      return -asNumber(evaluate(expr.inner, scope), "unary '-'");
    case "not":
      return !truthy(evaluate(expr.inner, scope));
    case "ternary":
      return truthy(evaluate(expr.condition, scope))
        ? evaluate(expr.then, scope)
        : evaluate(expr.otherwise, scope);
    case "binary":
      return evaluateBinary(expr.op, expr.left, expr.right, scope);
    case "call":
      return evaluateCall(expr.name, expr.args.map((arg) => evaluate(arg, scope)));
  }
}

function evaluateBinary(op: string, leftExpr: Expr, rightExpr: Expr, scope: Scope): JsonValue {
  if (op === "&&") return truthy(evaluate(leftExpr, scope)) && truthy(evaluate(rightExpr, scope));
  if (op === "||") return truthy(evaluate(leftExpr, scope)) || truthy(evaluate(rightExpr, scope));
  const left = evaluate(leftExpr, scope);
  const right = evaluate(rightExpr, scope);
  switch (op) {
    case "+":
      if (typeof left === "string" && typeof right === "string") return left + right;
      return asNumber(left, "'+'") + asNumber(right, "'+'");
    case "-":
      return asNumber(left, "'-'") - asNumber(right, "'-'");
    case "*":
      return asNumber(left, "'*'") * asNumber(right, "'*'");
    case "/": {
      const divisor = asNumber(right, "'/'");
      if (divisor === 0) throw new ExtensionScriptError("division by zero");
      return asNumber(left, "'/'") / divisor;
    }
    case "%": {
      const divisor = asNumber(right, "'%'");
      if (divisor === 0) throw new ExtensionScriptError("division by zero");
      return asNumber(left, "'%'") % divisor;
    }
    case "==":
      return valuesEqual(left, right);
    case "!=":
      return !valuesEqual(left, right);
    case "<":
      return compare(left, right) < 0;
    case "<=":
      return compare(left, right) <= 0;
    case ">":
      return compare(left, right) > 0;
    case ">=":
      return compare(left, right) >= 0;
    default:
      throw new ExtensionScriptError(`unsupported operator: ${op}`);
  }
}

function collectNumbers(values: JsonValue[], name: string): number[] {
  const [target, field] = values;
  if (!Array.isArray(target)) throw new ExtensionScriptError(`${name} requires an array`);
  const numbers: number[] = [];
  for (const item of target) {
    const value = typeof field === "string" ? fieldPath(item, field) : item;
    if (typeof value === "number") numbers.push(value);
  }
  return numbers;
}

function compareWhere(actual: JsonValue, op: string, expected: JsonValue): boolean {
  if (op === "contains") {
    if (typeof actual === "string" && typeof expected === "string") return actual.includes(expected);
    if (Array.isArray(actual)) return actual.some((item) => valuesEqual(item, expected));
    return false;
  }
  const ordering = compare(actual, expected);
  switch (op) {
    case "==":
      return valuesEqual(actual, expected) || ordering === 0;
    case "!=":
      return !valuesEqual(actual, expected) && ordering !== 0;
    case "<":
      return ordering < 0;
    case "<=":
      return ordering <= 0;
    case ">":
      return ordering > 0;
    case ">=":
      return ordering >= 0;
    default:
      throw new ExtensionScriptError(`unknown where operator: ${op}`);
  }
}

function evaluateCall(name: string, values: JsonValue[]): JsonValue {
  switch (name) {
    case "count":
    case "len": {
      const [value] = values;
      if (Array.isArray(value)) return value.length;
      if (typeof value === "string") return [...value].length;
      if (value !== null && typeof value === "object") return Object.keys(value).length;
      return value === null ? 0 : 1;
    }
    case "sum":
    case "avg":
    case "min":
    case "max": {
      const numbers = collectNumbers(values, name);
      if (numbers.length === 0) return null;
      if (name === "sum") return numbers.reduce((a, b) => a + b, 0);
      if (name === "avg") return numbers.reduce((a, b) => a + b, 0) / numbers.length;
      return name === "min" ? Math.min(...numbers) : Math.max(...numbers);
    }
    case "first":
    case "last": {
      const [value] = values;
      if (!Array.isArray(value)) throw new ExtensionScriptError(`${name} requires an array`);
      return name === "first" ? (value[0] ?? null) : (value[value.length - 1] ?? null);
    }
    case "where": {
      const [target, field, op, expected] = values;
      if (!Array.isArray(target)) throw new ExtensionScriptError("where requires an array");
      if (typeof field !== "string") throw new ExtensionScriptError("where field must be a string");
      if (typeof op !== "string") throw new ExtensionScriptError("where op must be a string");
      return target.filter((item) => compareWhere(fieldPath(item, field), op, expected));
    }
    case "if":
      return truthy(values[0]) ? values[1] : values[2];
    case "coalesce":
      return values.find((value) => value !== null) ?? null;
    case "round":
      return Math.round(asNumber(values[0], "round"));
    case "floor":
      return Math.floor(asNumber(values[0], "floor"));
    case "ceil":
      return Math.ceil(asNumber(values[0], "ceil"));
    case "abs":
      return Math.abs(asNumber(values[0], "abs"));
    case "lower":
      return String(values[0]).toLowerCase();
    case "upper":
      return String(values[0]).toUpperCase();
    case "contains": {
      const [target, needle] = values;
      if (typeof target === "string" && typeof needle === "string") return target.includes(needle);
      if (Array.isArray(target)) return target.some((item) => valuesEqual(item, needle));
      throw new ExtensionScriptError("contains requires strings or an array");
    }
    case "starts_with": {
      const [target, prefix] = values;
      if (typeof target !== "string" || typeof prefix !== "string") {
        throw new ExtensionScriptError("starts_with requires strings");
      }
      return target.startsWith(prefix);
    }
    case "join": {
      const [target, sep] = values;
      if (!Array.isArray(target)) throw new ExtensionScriptError("join requires an array");
      return target
        .map((item) => (typeof item === "string" ? item : JSON.stringify(item)))
        .join(typeof sep === "string" ? sep : "");
    }
    // Сетевых и файловых API в языке нет — вызов невозможен по построению.
    default:
      throw new ExtensionScriptError(`unknown function: ${name}`);
  }
}

// --- Публичный API -----------------------------------------------------------

/** Вычислить программу (выражение или карту выражений) на входных данных. */
export function evaluateProgram(source: string, input: JsonValue): JsonValue {
  const program = parseProgram(source);
  const scope: Scope = new Map();
  if (input !== null && typeof input === "object" && !Array.isArray(input)) {
    for (const [key, value] of Object.entries(input)) scope.set(key, value);
  } else {
    scope.set("value", input);
  }
  if (program.kind === "single") return evaluate(program.expr, scope);
  const state: Record<string, JsonValue> = {};
  for (const [key, expr] of program.entries) {
    const value = evaluate(expr, scope);
    scope.set(key, value);
    state[key] = value;
  }
  return state;
}

/** Рендер виджета-расширения: config → computed state (§11.4). */
export function evaluateExtensionConfig(
  config: ExtensionWidgetConfig,
  input: JsonValue,
): JsonValue {
  return evaluateProgram(config.script, input);
}

/** Проверка синтаксиса сценария без исполнения (установка расширения). */
export function validateProgram(source: string): void {
  parseProgram(source);
}
