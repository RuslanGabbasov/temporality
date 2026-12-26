// В проекте нет @types/node (приложение работает в браузере); тесты
// контракта стилей читают CSS с диска функциями fs/path/url.
// Ambient-декларация — файл-скрипт, не аугментация: работает без пакета
// node-типов (паттерн debugger/src/fsShim.d.ts).
declare module "fs" {
  export function readFileSync(path: string, encoding: "utf8"): string;
  export function readdirSync(path: string): string[];
  export function statSync(path: string): { isDirectory(): boolean };
}

// Те же модули с префиксом node: — форма, принятая в новом коде.
declare module "node:fs" {
  export function readFileSync(path: string, encoding: "utf8"): string;
  export function readdirSync(path: string): string[];
  export function statSync(path: string): { isDirectory(): boolean };
}

declare module "node:path" {
  export function join(...parts: string[]): string;
  export function relative(from: string, to: string): string;
}

declare module "node:url" {
  export function fileURLToPath(url: URL | string): string;
}
