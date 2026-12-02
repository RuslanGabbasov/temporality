import type { CSSProperties } from 'react'

// Shared inline-style vocabulary for the workday areas — the same CSS-variable
// skin the brief cards use (see brief/PersonalBrief.tsx), kept here so the
// area components stay about behaviour.

export const cardStyle: CSSProperties = {
  border: '1px solid var(--tm-border)',
  borderRadius: '8px',
  padding: '0.9rem 1rem',
  marginBottom: '0.8rem',
  background: 'var(--tm-surface)',
}

export const sectionTitleStyle: CSSProperties = {
  fontSize: '0.82rem',
  fontWeight: 600,
  textTransform: 'uppercase',
  letterSpacing: '0.04em',
  color: 'var(--tm-text-3)',
  marginBottom: '0.45rem',
}

export const sectionHeadStyle: CSSProperties = {
  ...sectionTitleStyle,
  display: 'flex',
  alignItems: 'center',
  gap: '0.4rem',
}

export const sectionIconStyle: CSSProperties = { color: 'var(--tm-teal, #4fbdba)', flexShrink: 0 }

export const rowStyle: CSSProperties = {
  display: 'flex',
  justifyContent: 'space-between',
  alignItems: 'baseline',
  gap: '0.5rem',
  padding: '0.28rem 0',
  fontSize: '0.84rem',
}

export const linkStyle: CSSProperties = {
  color: 'var(--tm-teal, #4fbdba)',
  cursor: 'pointer',
  background: 'none',
  border: 'none',
  padding: 0,
  fontSize: '0.78rem',
}

export const mutedStyle: CSSProperties = { color: 'var(--tm-text-3)', fontSize: '0.76rem' }

// ---- Two-column «Мой день» composition ----

/** The two columns: plan on the left, context on the right. Stacks on
 *  narrow screens. */
export const columnsStyle: CSSProperties = {
  display: 'grid',
  gridTemplateColumns: 'minmax(0, 3fr) minmax(0, 2fr)',
  gap: '0.8rem',
  alignItems: 'start',
}

export const columnStyle: CSSProperties = { minWidth: 0, display: 'flex', flexDirection: 'column', gap: '0.8rem' }

/** A section whose header is a full-width toggle; the body only mounts
 *  while open. */
export const sectionBodyStyle: CSSProperties = { marginTop: '0.45rem' }

/** A compact list row: checkbox, title, chips, one «⋯» menu. */
export const rowCompactStyle: CSSProperties = {
  display: 'flex',
  alignItems: 'center',
  gap: '0.4rem',
  padding: '0.28rem 0',
  fontSize: '0.82rem',
  borderBottom: '1px solid var(--tm-border)',
}

/** The row's title. Element-agnostic: on a <span> it is just text, on a
 *  <button> (the expand toggle) it must also shed the browser's button chrome —
 *  otherwise the grey background, border and non-inherited font leak through. */
export const rowTitleStyle: CSSProperties = {
  flex: 1, minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap',
  textAlign: 'left', cursor: 'pointer',
  background: 'none', border: 'none', padding: 0, margin: 0,
  font: 'inherit', color: 'inherit', lineHeight: 'inherit',
}

/** The single per-row affordance that opens the settings popover. */
export const iconButtonStyle: CSSProperties = {
  background: 'none', border: 'none', padding: '0.1rem 0.3rem', borderRadius: 4,
  color: 'var(--tm-text-3)', cursor: 'pointer', fontSize: '0.9rem', lineHeight: 1, flexShrink: 0,
}

/** Scrollable list body (tasks / inbox) — keeps the page to one screen. */
export const scrollBodyStyle = (maxHeight: string): CSSProperties => ({
  maxHeight, overflowY: 'auto', marginTop: '0.35rem',
})

export const errorStyle: CSSProperties = {
  color: 'var(--tm-danger)', fontSize: '0.76rem', padding: '0.2rem 0',
}

export const inputStyle: CSSProperties = {
  fontSize: '0.8rem',
  padding: '0.3rem 0.5rem',
  background: 'var(--tm-raised)',
  border: '1px solid var(--tm-border)',
  borderRadius: 6,
  color: 'var(--tm-text)',
}

export const tinyInputStyle: CSSProperties = {
  ...inputStyle,
  padding: '0.15rem 0.3rem',
  fontSize: '0.74rem',
}

export const checkboxStyle = (done: boolean): CSSProperties => ({
  width: 16,
  height: 16,
  flexShrink: 0,
  display: 'inline-flex',
  alignItems: 'center',
  justifyContent: 'center',
  border: done ? 'none' : '1px solid var(--tm-border)',
  borderRadius: 4,
  background: done ? 'var(--tm-teal, #4fbdba)' : 'transparent',
  color: '#fff',
  cursor: 'pointer',
  padding: 0,
})

export type ChipTone = 'neutral' | 'teal' | 'danger' | 'warn' | 'muted'

const CHIP_FG: Record<ChipTone, string> = {
  neutral: 'var(--tm-text-2)',
  teal: '#fff',
  danger: '#fff',
  warn: '#fff',
  muted: 'var(--tm-text-3)',
}

const CHIP_BG: Record<ChipTone, string> = {
  neutral: 'var(--tm-raised)',
  teal: 'var(--tm-teal, #4fbdba)',
  danger: 'var(--tm-danger)',
  warn: 'var(--tm-warning)',
  muted: 'transparent',
}

export const chipStyle = (tone: ChipTone = 'neutral'): CSSProperties => ({
  background: CHIP_BG[tone],
  color: CHIP_FG[tone],
  border: tone === 'muted' ? '1px solid var(--tm-border)' : 'none',
  borderRadius: 999,
  fontSize: '0.66rem',
  fontWeight: 600,
  padding: '0.05rem 0.5rem',
  whiteSpace: 'nowrap',
  flexShrink: 0,
})
