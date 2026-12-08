// Общая логика содержательного сравнения документов живёт в
// @temporality/ui-core; реэкспорт держит прежние имена модуля для
// потребителей и тестов.
export {
  blockSignature,
  diffMarkdown,
  diffWords,
  segmentMarkdown,
  type DiffRow,
  type DiffRowKind,
  type MarkdownDiff,
  type MdBlock,
  type MdBlockKind,
  type WordChange,
  type WordOp,
} from "@temporality/ui-core";
