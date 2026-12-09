// Логика перекрёстных ссылок тела артефакта (сноски, @artifact-упоминания,
// ссылки artifact:) живёт в @temporality/ui-core/document/links (общая с
// десктопом, эталон — веб); реэкспорт держит прежние имена модуля для
// потребителей и тестов.
export * from '@temporality/ui-core/document/links'
