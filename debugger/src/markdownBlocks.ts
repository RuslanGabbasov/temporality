// Общая логика членения артефакта на markdown/presentation-блоки живёт в
// @temporality/ui-core/presentation/markdownBlocks (docs/presentation-engine.md
// × docs/artifact-registry.md); реэкспорт держит прежние имена модуля для
// потребителей и тестов.
export * from '@temporality/ui-core/presentation/markdownBlocks'
