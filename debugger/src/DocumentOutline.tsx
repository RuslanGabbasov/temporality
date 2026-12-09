import { type RefObject } from 'react'
import { ChevronRight } from '@carbon/icons-react'
import { useT } from './i18n'
import { OutlineTree } from '@temporality/ui-core/document/outline'

// Общая логика outline живёт в @temporality/ui-core (эталон — DocumentOutline
// веба); реэкспорт держит прежние имена модуля для потребителей и тестов.
export { parseOutline, type OutlineHeading } from '@temporality/ui-core'

// Тонкая обёртка веба: иконка-шеврон (Carbon) и локализованные подписи
// инжектируются в общий OutlineTree.
export default function DocumentOutline({ content, rootRef }: {
  content: string
  rootRef: RefObject<HTMLElement | null>
}) {
  const t = useT()
  return (
    <OutlineTree
      content={content}
      rootRef={rootRef}
      title={t('artifacts.outline_title') ?? 'Contents'}
      toggleHint={t('artifacts.outline_toggle') ?? undefined}
      Icon={ChevronRight}
    />
  )
}
