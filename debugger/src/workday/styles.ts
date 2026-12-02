import type { CSSProperties } from 'react'

// Shared inline-style vocabulary for the workday areas — the same CSS-variable
// skin the brief cards use (see brief/PersonalBrief.tsx), kept here so the
// area components stay about behaviour.
//
// Text hierarchy (the «мутный» fix): primary content paints with the theme's
// strongest token (--tm-text), structural labels with --tm-text-2, secondary
// meta (timestamps, hints, counts) with --tm-text-3 — nothing important lives
// in the faintest tone. Spacing rides the 0.4 / 0.8 / 1.2rem rhythm with
// section headers keeping one consistent 0.9rem gap below and cards keeping
// ≥ 1rem to the next section.

export const cardStyle: CSSProperties = {
  border: '1px solid var(--tm-border)',
  borderRadius: '8px',
  padding: '0.9rem 1rem',
  marginBottom: '1rem',
  background: 'var(--tm-surface)',
}

export const sectionTitleStyle: CSSProperties = {
  fontSize: '0.82rem',
  fontWeight: 600,
  textTransform: 'uppercase',
  letterSpacing: '0.04em',
  color: 'var(--tm-text-2)',
  marginBottom: '0.9rem',
}

export const sectionHeadStyle: CSSProperties = {
  ...sectionTitleStyle,
  display: 'flex',
  alignItems: 'center',
  gap: '0.4rem',
}

/** Icons ride the label tone — the accent is for actions and active state. */
export const sectionIconStyle: CSSProperties = { color: 'var(--tm-text-2)', flexShrink: 0 }

/** Compact sub-headers inside a card (DayReview rows, «Не распределено») —
 *  the same uppercase pattern, a smaller gap below. */
export const subHeadStyle: CSSProperties = {
  fontSize: '0.76rem',
  fontWeight: 600,
  textTransform: 'uppercase',
  letterSpacing: '0.04em',
  color: 'var(--tm-text-2)',
  marginBottom: '0.4rem',
}

export const rowStyle: CSSProperties = {
  display: 'flex',
  justifyContent: 'space-between',
  alignItems: 'baseline',
  gap: '0.5rem',
  padding: '0.28rem 0',
  fontSize: '0.84rem',
  color: 'var(--tm-text)',
}

export const linkStyle: CSSProperties = {
  color: 'var(--tm-teal, #4fbdba)',
  cursor: 'pointer',
  background: 'none',
  border: 'none',
  padding: 0,
  fontSize: '0.8rem',
}

export const mutedStyle: CSSProperties = { color: 'var(--tm-text-3)', fontSize: '0.76rem' }

/** A cheap empty state: ONE compact line — the section label and the hint on
 *  the same row. No tall padding, no decorative icon on emptiness. */
export const emptyLineCardStyle: CSSProperties = {
  border: '1px solid var(--tm-border)',
  borderRadius: '8px',
  padding: '0.42rem 1rem',
  marginBottom: '1rem',
  background: 'var(--tm-surface)',
  display: 'flex',
  alignItems: 'center',
  gap: '0.6rem',
  flexWrap: 'wrap',
  fontSize: '0.78rem',
}

export const emptyLineLabelStyle: CSSProperties = {
  fontSize: '0.78rem',
  fontWeight: 600,
  textTransform: 'uppercase',
  letterSpacing: '0.04em',
  color: 'var(--tm-text-2)',
  flexShrink: 0,
}

// ---- Two-column «Мой день» composition ----

/** The two columns: the plan on the left, the context on the right. Stacks on
 *  narrow screens. */
export const columnsStyle: CSSProperties = {
  display: 'grid',
  gridTemplateColumns: 'minmax(0, 3fr) minmax(0, 2fr)',
  gap: '1rem',
  alignItems: 'start',
}

/** Cards carry their own section-to-section margin (cardStyle), so the column
 *  only needs to avoid double gaps. */
export const columnStyle: CSSProperties = { minWidth: 0, display: 'flex', flexDirection: 'column', gap: 0 }

/** A section whose header is a full-width toggle; the body only mounts
 *  while open. */
export const sectionBodyStyle: CSSProperties = { marginTop: '0.45rem' }

/** A compact list row: checkbox, title, chips, one «⋯» menu. */
export const rowCompactStyle: CSSProperties = {
  display: 'flex',
  alignItems: 'center',
  gap: '0.4rem',
  padding: '0.28rem 0',
  fontSize: '0.84rem',
  color: 'var(--tm-text)',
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
  color: 'var(--tm-danger)', fontSize: '0.78rem', padding: '0.2rem 0',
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
  fontSize: '0.76rem',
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
  color: 'var(--tm-white)',
  cursor: 'pointer',
  padding: 0,
})

export type ChipTone = 'neutral' | 'teal' | 'danger' | 'warn' | 'muted'

const CHIP_FG: Record<ChipTone, string> = {
  neutral: 'var(--tm-text-2)',
  teal: 'var(--tm-white)',
  danger: 'var(--tm-white)',
  warn: 'var(--tm-white)',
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

/** The same semantic colors at a smaller visual weight — for status chips
 *  riding inside dense list rows. */
export const chipInListStyle: CSSProperties = {
  fontSize: '0.63rem',
  fontWeight: 500,
  padding: '0.02rem 0.42rem',
  opacity: 0.92,
}
