import { useEffect, useRef } from 'react'
import { useConfirm } from './ConfirmDialog'
import { useT } from './i18n'

/** Compare the complete draft with its value when the form was opened. */
export function useUnsavedChanges(open: boolean, draft: unknown, onClose: () => void) {
  const t = useT()
  const { confirmDialog, dialog } = useConfirm()
  const snapshot = JSON.stringify(draft)
  const initial = useRef(snapshot)
  const wasOpen = useRef(false)
  const confirming = useRef(false)

  useEffect(() => {
    if (open && !wasOpen.current) initial.current = snapshot
    wasOpen.current = open
  }, [open, snapshot])

  const requestClose = async () => {
    if (confirming.current) return
    if (snapshot === initial.current) {
      onClose()
      return
    }
    confirming.current = true
    try {
      if (await confirmDialog({
        title: t('modal.unsaved_title'),
        body: t('modal.unsaved_body'),
        confirmLabel: t('modal.discard'),
        cancelLabel: t('modal.keep_editing'),
        danger: true,
      })) onClose()
    } finally {
      confirming.current = false
    }
  }

  // Render after the form modal so the confirmation is visually on top.
  return { requestClose, dialog }
}
