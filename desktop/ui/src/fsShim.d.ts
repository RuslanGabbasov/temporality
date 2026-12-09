// В проекте нет @types/node (приложение работает в браузере); тесты
// контракта стилей читают CSS с диска той же одной функцией fs.
// Ambient-декларация — файл-скрипт, не аугментация: работает без пакета
// node-типов (паттерн debugger/src/fsShim.d.ts).
declare module "fs" {
  export function readFileSync(path: string, encoding: "utf8"): string;
}
