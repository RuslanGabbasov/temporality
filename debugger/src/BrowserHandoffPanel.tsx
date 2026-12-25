import { useCallback, useEffect, useRef, useState } from 'react'
import { browserLiveView, browserLiveInput, browserLiveFields, type BrowserLiveSnapshot, type BrowserFormListing } from './kernelApi'
import { useT } from './i18n'

/** Browser handoff panel (docs/interactive-HITL.md §9): the human's window
 *  into the agent's own tab. Two modes, switchable:
 *  - Page: live screenshot (~1s poll), clicks forwarded over CDP, text into
 *    the focused element, special keys, wheel scrolling. NOTE the wheel
 *    listener is NATIVE with passive:false — React's synthetic onWheel is
 *    registered passive, preventDefault does nothing and the page behind
 *    scrolled along (the reported bug);
 *  - Fields: the page's visible form controls as a labeled list — fill
 *    fields and press buttons by name. Works even when the page renders
 *    unstyled (the Lightpanda CSS limitation: hh.ru arrived as black text
 *    on white with inputs as tiny dots — inoperable by pixels, trivial by
 *    the fields list).
 *  The run is paused on a browser_help question the whole time; «Готово»
 *  answers it and the agent resumes in this same tab. */
export default function BrowserHandoffPanel({ project, runId, onDone, doneLabel }: {
  project: string
  runId: string
  /** Answer the browser_help question (approved, note) — the caller owns the
   *  approval endpoint and the card state. */
  onDone: (note: string) => void
  doneLabel?: string
}) {
  const t = useT()
  const [mode, setMode] = useState<'page' | 'fields'>('page')
  const [snapshot, setSnapshot] = useState<BrowserLiveSnapshot | null>(null)
  const [listing, setListing] = useState<BrowserFormListing | null>(null)
  const [error, setError] = useState('')
  const [text, setText] = useState('')
  const [fieldDrafts, setFieldDrafts] = useState<Record<number, string>>({})
  const [note, setNote] = useState('')
  const [busy, setBusy] = useState(false)
  const imgRef = useRef<HTMLImageElement | null>(null)
  const viewportRef = useRef<HTMLDivElement | null>(null)
  const pollRef = useRef<number | null>(null)
  const scrollStateRef = useRef<{ project: string; runId: string; cssW: number; cssH: number } | null>(null)

  const poll = useCallback(async () => {
    try {
      const next = await browserLiveView(project, runId)
      setSnapshot(next)
      setError('')
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }, [project, runId])

  const loadFields = useCallback(async () => {
    try {
      const next = await browserLiveFields(project, runId)
      setListing(next)
      setError('')
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }, [project, runId])

  // One poll loop while the panel is mounted: the kernel serves single
  // screenshots over CDP (headless — no push), and a ~1s cadence is plenty
  // for a login/captcha flow. The loop stops on unmount; a transport hiccup
  // keeps polling (the tab may just be busy navigating). Fields mode polls
  // the listing instead — the DOM changes after every action.
  useEffect(() => {
    if (mode === 'page') {
      void poll()
      pollRef.current = window.setInterval(() => { void poll() }, 1000)
    } else {
      void loadFields()
    }
    return () => { if (pollRef.current !== null) { window.clearInterval(pollRef.current); pollRef.current = null } }
  }, [mode, poll, loadFields])

  // Native wheel listener on the live view: React registers synthetic wheel
  // handlers PASSIVE, so preventDefault is a no-op and the chat feed behind
  // the card scrolled along with the page. A non-passive native listener
  // stops the event cold and forwards it into the tab instead.
  useEffect(() => {
    const el = viewportRef.current
    if (!el || mode !== 'page') return
    const onWheel = (e: WheelEvent) => {
      e.preventDefault()
      e.stopPropagation()
      const state = scrollStateRef.current
      if (!state) return
      void browserLiveInput(state.project, state.runId, {
        type: 'scroll', x: Math.round(state.cssW / 2), y: Math.round(state.cssH / 2), delta_y: e.deltaY,
      }).catch(() => { /* the poll surfaces transport problems */ })
    }
    el.addEventListener('wheel', onWheel, { passive: false })
    return () => el.removeEventListener('wheel', onWheel)
  }, [mode, snapshot?.css_width, snapshot?.css_height, project, runId])

  useEffect(() => {
    if (snapshot) scrollStateRef.current = { project, runId, cssW: snapshot.css_width, cssH: snapshot.css_height }
  }, [snapshot, project, runId])

  const dispatch = async (input: Parameters<typeof browserLiveInput>[2]) => {
    setBusy(true)
    try {
      await browserLiveInput(project, runId, input)
      setError('')
      if (mode === 'fields') void loadFields()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }

  // Click forwarding: the displayed image is scaled, the page expects CSS
  // viewport coordinates — scale by natural/displayed ratio, then by the
  // CSS viewport size the kernel reported (retina screenshots are bigger
  // than the CSS viewport).
  const forwardClick = (e: React.MouseEvent<HTMLImageElement>) => {
    const img = imgRef.current
    if (!img || !snapshot) return
    const rect = img.getBoundingClientRect()
    const naturalX = (e.clientX - rect.left) * (img.naturalWidth / rect.width)
    const naturalY = (e.clientY - rect.top) * (img.naturalHeight / rect.height)
    const cssX = img.naturalWidth > 0 ? naturalX * (snapshot.css_width / img.naturalWidth) : naturalX
    const cssY = img.naturalHeight > 0 ? naturalY * (snapshot.css_height / img.naturalHeight) : naturalY
    void dispatch({ type: 'click', x: Math.round(cssX), y: Math.round(cssY) })
  }

  return (
    <div data-testid="browser-handoff-panel" style={{ border: '1px solid var(--tm-teal)', borderRadius: '8px', padding: '0.6rem', marginTop: '0.5rem', background: 'var(--tm-raised)' }}>
      <div style={{ display: 'flex', alignItems: 'baseline', gap: '0.5rem', marginBottom: '0.4rem', fontSize: '0.72rem', flexWrap: 'wrap' }}>
        <span style={{ fontWeight: 600 }}>🌐 {t('browser.handoff_title')}</span>
        <span style={{ color: 'var(--tm-text-3)', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', flex: 1, minWidth: 0 }} title={snapshot?.url ?? listing?.url}>{snapshot?.url ?? listing?.url ?? '…'}</span>
        <span style={{ display: 'flex', gap: '0.25rem', marginLeft: 'auto' }}>
          <button
            onClick={() => setMode('page')}
            style={{ background: mode === 'page' ? 'var(--tm-teal)' : 'var(--tm-elevated)', border: '1px solid var(--tm-border)', borderRadius: '4px', color: mode === 'page' ? '#fff' : 'var(--tm-text-2)', cursor: 'pointer', fontSize: '0.68rem', padding: '0.2rem 0.5rem' }}
          >{t('browser.handoff_mode_page')}</button>
          <button
            onClick={() => setMode('fields')}
            style={{ background: mode === 'fields' ? 'var(--tm-teal)' : 'var(--tm-elevated)', border: '1px solid var(--tm-border)', borderRadius: '4px', color: mode === 'fields' ? '#fff' : 'var(--tm-text-2)', cursor: 'pointer', fontSize: '0.68rem', padding: '0.2rem 0.5rem' }}
          >{t('browser.handoff_mode_fields')}</button>
        </span>
      </div>
      {error && <div style={{ color: 'var(--tm-danger)', fontSize: '0.7rem', marginBottom: '0.3rem' }}>{error}</div>}

      {mode === 'page' ? (
        <>
          <div ref={viewportRef} style={{ border: '1px solid var(--tm-border)', borderRadius: '4px', overflow: 'hidden', background: '#fff', marginBottom: '0.45rem' }}>
            {snapshot?.image ? (
              <img
                ref={imgRef}
                src={snapshot.image}
                alt={t('browser.handoff_alt')}
                onClick={forwardClick}
                style={{ width: '100%', display: 'block', cursor: 'pointer' }}
              />
            ) : (
              <div style={{ padding: '2rem', textAlign: 'center', color: 'var(--tm-text-3)', fontSize: '0.75rem' }}>{t('browser.handoff_loading')}</div>
            )}
          </div>
          <div style={{ display: 'flex', gap: '0.35rem', alignItems: 'center', marginBottom: '0.4rem' }}>
            <input
              value={text}
              onChange={(e) => setText(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault()
                  if (text) void dispatch({ type: 'text', text }).then(() => setText(''))
                }
              }}
              placeholder={t('browser.handoff_type_placeholder')}
              aria-label={t('browser.handoff_type_placeholder')}
              style={{ flex: 1, minWidth: 0, background: 'var(--tm-surface)', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-text)', fontSize: '0.78rem', padding: '0.3rem 0.5rem' }}
            />
            <button
              disabled={busy || !text}
              onClick={() => void dispatch({ type: 'text', text }).then(() => setText(''))}
              style={{ background: 'var(--tm-elevated)', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-text)', cursor: 'pointer', fontSize: '0.72rem', padding: '0.3rem 0.6rem' }}
            >{t('browser.handoff_type_send')}</button>
          </div>
          <div style={{ display: 'flex', gap: '0.3rem', flexWrap: 'wrap', marginBottom: '0.45rem' }}>
            {['Enter', 'Tab', 'Backspace', 'Escape'].map((key) => (
              <button
                key={key}
                disabled={busy}
                onClick={() => void dispatch({ type: 'key', key })}
                style={{ background: 'var(--tm-elevated)', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-text-2)', cursor: 'pointer', fontSize: '0.68rem', padding: '0.2rem 0.5rem' }}
              >{key}</button>
            ))}
          </div>
        </>
      ) : (
        <div data-testid="browser-handoff-fields" style={{ marginBottom: '0.45rem' }}>
          {!listing ? (
            <div style={{ padding: '1rem', textAlign: 'center', color: 'var(--tm-text-3)', fontSize: '0.75rem' }}>{t('browser.handoff_loading')}</div>
          ) : (
            <>
              {listing.fields.length === 0 && listing.buttons.length === 0 && (
                <div style={{ padding: '0.5rem', color: 'var(--tm-text-3)', fontSize: '0.72rem' }}>{t('browser.handoff_fields_empty')}</div>
              )}
              {listing.fields.map((field) => (
                <div key={`f${field.index}`} style={{ display: 'flex', gap: '0.35rem', alignItems: 'center', marginBottom: '0.3rem' }}>
                  <span style={{ fontSize: '0.7rem', color: 'var(--tm-text-2)', flex: '0 0 9rem', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }} title={field.label || field.placeholder || field.name}>
                    {field.label || field.placeholder || field.name || `#${field.index}`}
                  </span>
                  <input
                    value={fieldDrafts[field.index] ?? field.value ?? ''}
                    onChange={(e) => setFieldDrafts((prev) => ({ ...prev, [field.index]: e.target.value }))}
                    placeholder={field.input_type === 'password' ? '••••' : (field.placeholder ?? '')}
                    type={field.input_type === 'password' ? 'password' : 'text'}
                    aria-label={field.label || field.name || `field-${field.index}`}
                    style={{ flex: 1, minWidth: 0, background: 'var(--tm-surface)', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-text)', fontSize: '0.78rem', padding: '0.25rem 0.45rem' }}
                  />
                  <button
                    disabled={busy}
                    onClick={() => void dispatch({ type: 'fill_field', index: field.index, text: fieldDrafts[field.index] ?? field.value ?? '' })}
                    style={{ background: 'var(--tm-elevated)', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-text)', cursor: 'pointer', fontSize: '0.68rem', padding: '0.25rem 0.5rem' }}
                  >{t('browser.handoff_field_fill')}</button>
                </div>
              ))}
              {listing.buttons.length > 0 && (
                <div style={{ display: 'flex', gap: '0.35rem', flexWrap: 'wrap', marginTop: '0.35rem' }}>
                  {listing.buttons.map((button) => (
                    <button
                      key={`b${button.index}`}
                      disabled={busy}
                      onClick={() => void dispatch({ type: 'click_element', index: button.index })}
                      style={{ background: 'var(--tm-elevated)', border: '1px solid var(--tm-teal)', borderRadius: '4px', color: 'var(--tm-teal)', cursor: 'pointer', fontSize: '0.72rem', padding: '0.3rem 0.7rem' }}
                    >{button.value || button.label || button.name || `button #${button.index}`}</button>
                  ))}
                  <button
                    disabled={busy}
                    onClick={() => void loadFields()}
                    style={{ background: 'none', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-text-2)', cursor: 'pointer', fontSize: '0.68rem', padding: '0.25rem 0.5rem' }}
                  >↻ {t('browser.handoff_fields_refresh')}</button>
                </div>
              )}
            </>
          )}
        </div>
      )}

      <div style={{ display: 'flex', gap: '0.4rem', alignItems: 'center' }}>
        <input
          value={note}
          onChange={(e) => setNote(e.target.value)}
          placeholder={t('browser.handoff_note_placeholder')}
          aria-label={t('browser.handoff_note_placeholder')}
          style={{ flex: 1, minWidth: 0, background: 'var(--tm-surface)', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-text)', fontSize: '0.78rem', padding: '0.3rem 0.5rem' }}
        />
        <button
          disabled={busy}
          onClick={() => onDone(note.trim())}
          style={{ background: 'var(--tm-teal)', border: 'none', borderRadius: '4px', color: '#fff', cursor: 'pointer', fontSize: '0.75rem', padding: '0.35rem 0.8rem', flexShrink: 0 }}
        >{doneLabel ?? t('browser.handoff_done')}</button>
      </div>
    </div>
  )
}
