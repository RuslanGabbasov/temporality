import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from 'react'

// A lightweight anchored popover: click on the trigger toggles, a click
// outside or Escape closes. Fixed positioning by the trigger's rect, so it
// survives overflow:hidden / sticky ancestors. One open at a time: opening
// closes the previous one (a module-level ref).

let closeCurrent: (() => void) | null = null

export function closeOpenPopover() {
  closeCurrent?.()
}

export default function Popover({ trigger, children, align = 'end', testId, disabled }: {
  /** The clickable element; gets onClick/aria injected via render props. */
  trigger: (props: { onClick: (e: React.MouseEvent) => void; 'aria-expanded': boolean }) => ReactNode
  children: (close: () => void) => ReactNode
  align?: 'start' | 'end'
  testId?: string
  disabled?: boolean
}) {
  const id = useId()
  const anchorRef = useRef<HTMLSpanElement>(null)
  const panelRef = useRef<HTMLDivElement>(null)
  const [open, setOpen] = useState(false)
  const [pos, setPos] = useState<{ top: number; left: number } | null>(null)

  const close = useCallback(() => {
    setOpen(false)
    if (closeCurrent === close) closeCurrent = null
  }, [])

  const toggle = useCallback((e: React.MouseEvent) => {
    e.stopPropagation()
    if (disabled) return
    if (open) { close(); return }
    closeCurrent?.()
    closeCurrent = close
    setOpen(true)
  }, [disabled, open, close])

  // Position after the panel mounts; re-measure on scroll/resize.
  useLayoutEffect(() => {
    if (!open) return
    const measure = () => {
      const a = anchorRef.current?.getBoundingClientRect()
      const p = panelRef.current
      if (!a) return
      const width = p?.offsetWidth ?? 0
      const left = align === 'end' ? a.right - width : a.left
      const maxLeft = Math.max(8, window.innerWidth - width - 8)
      setPos({ top: a.bottom + 4, left: Math.min(Math.max(8, left), maxLeft) })
    }
    measure()
    window.addEventListener('resize', measure)
    window.addEventListener('scroll', measure, true)
    return () => {
      window.removeEventListener('resize', measure)
      window.removeEventListener('scroll', measure, true)
    }
  }, [open, align])

  useEffect(() => {
    if (!open) return
    const onDown = (e: MouseEvent) => {
      const target = e.target as Node
      if (panelRef.current?.contains(target) || anchorRef.current?.contains(target)) return
      close()
    }
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') close() }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [open, close])

  return (
    <span ref={anchorRef} data-popover-anchor={id} style={{ position: 'relative', display: 'inline-flex' }}>
      {trigger({ onClick: toggle, 'aria-expanded': open })}
      {open && (
        <div
          ref={panelRef}
          data-testid={testId}
          role="dialog"
          onClick={(e) => e.stopPropagation()}
          style={{
            position: 'fixed',
            top: pos?.top ?? -9999,
            left: pos?.left ?? -9999,
            zIndex: 1000,
            minWidth: '13rem',
            maxWidth: 'min(22rem, calc(100vw - 1rem))',
            padding: '0.4rem',
            border: '1px solid var(--tm-border)',
            borderRadius: 8,
            background: 'var(--tm-surface)',
            boxShadow: '0 8px 24px rgba(0,0,0,0.28)',
            fontSize: '0.8rem',
            visibility: pos ? 'visible' : 'hidden',
          }}
        >
          {children(close)}
        </div>
      )}
    </span>
  )
}

/** A menu row inside a Popover. */
export function MenuRow({ onClick, danger, disabled, children, testId, title }: {
  onClick?: () => void
  danger?: boolean
  disabled?: boolean
  children: ReactNode
  testId?: string
  /** Hover hint — kind menus use it to explain what each kind means. */
  title?: string
}) {
  return (
    <button
      type="button"
      data-testid={testId}
      disabled={disabled}
      title={title}
      onClick={(e) => { e.stopPropagation(); onClick?.() }}
      style={{
        display: 'flex', alignItems: 'center', gap: '0.4rem', width: '100%',
        padding: '0.3rem 0.45rem', border: 'none', borderRadius: 6, textAlign: 'left',
        background: 'transparent', cursor: disabled ? 'default' : 'pointer', fontSize: '0.8rem',
        color: danger ? 'var(--tm-danger)' : disabled ? 'var(--tm-text-3)' : 'var(--tm-text)',
      }}
    >
      {children}
    </button>
  )
}

/** A labelled field row (select/input) inside a Popover. */
export function MenuField({ label, children }: { label: string; children: ReactNode }) {
  return (
    <label style={{ display: 'grid', gridTemplateColumns: '5.5rem 1fr', alignItems: 'center', gap: '0.4rem', padding: '0.25rem 0.45rem', fontSize: '0.76rem', color: 'var(--tm-text-2)' }}>
      <span>{label}</span>
      {children}
    </label>
  )
}

export function MenuDivider() {
  return <div style={{ height: 1, background: 'var(--tm-border)', margin: '0.3rem 0' }} />
}
