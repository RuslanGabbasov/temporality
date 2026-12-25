import { useCallback, useEffect, useRef, useState } from 'react'
import { browserLiveView, browserLiveInput, type BrowserLiveSnapshot } from './kernelApi'
import { useT } from './i18n'

/** Browser handoff panel (docs/interactive-HITL.md §9): the human's window
 *  into the agent's own tab. Live screenshot (~1s poll, data URL), clicks
 *  forwarded over CDP onto the real page, a text field that types into the
 *  focused element (login/password — never journaled anywhere), special keys
 *  and scrolling. The run is paused on a browser_help question the whole
 *  time; «Готово» answers it and the agent resumes in this same tab with the
 *  session (cookies) the human established. */
export default function BrowserHandoffPanel({ project, runId, onDone, doneLabel }: {
  project: string
  runId: string
  /** Answer the browser_help question (approved, note) — the caller owns the
   *  approval endpoint and the card state. */
  onDone: (note: string) => void
  doneLabel?: string
}) {
  const t = useT()
  const [snapshot, setSnapshot] = useState<BrowserLiveSnapshot | null>(null)
  const [error, setError] = useState('')
  const [text, setText] = useState('')
  const [note, setNote] = useState('')
  const [busy, setBusy] = useState(false)
  const imgRef = useRef<HTMLImageElement | null>(null)
  const pollRef = useRef<number | null>(null)

  const poll = useCallback(async () => {
    try {
      const next = await browserLiveView(project, runId)
      setSnapshot(next)
      setError('')
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }, [project, runId])

  // One poll loop while the panel is mounted: the kernel serves single
  // screenshots over CDP (headless — no push), and a ~1s cadence is plenty
  // for a login/captcha flow. The loop stops on unmount; a transport hiccup
  // keeps polling (the tab may just be busy navigating).
  useEffect(() => {
    void poll()
    pollRef.current = window.setInterval(() => { void poll() }, 1000)
    return () => { if (pollRef.current !== null) window.clearInterval(pollRef.current) }
  }, [poll])

  const dispatch = async (input: Parameters<typeof browserLiveInput>[2]) => {
    setBusy(true)
    try {
      await browserLiveInput(project, runId, input)
      setError('')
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

  const forwardScroll = (e: React.WheelEvent<HTMLImageElement>) => {
    if (!snapshot) return
    void dispatch({ type: 'scroll', x: Math.round(snapshot.css_width / 2), y: Math.round(snapshot.css_height / 2), delta_y: e.deltaY })
  }

  return (
    <div data-testid="browser-handoff-panel" style={{ border: '1px solid var(--tm-teal)', borderRadius: '8px', padding: '0.6rem', marginTop: '0.5rem', background: 'var(--tm-raised)' }}>
      <div style={{ display: 'flex', alignItems: 'baseline', gap: '0.5rem', marginBottom: '0.4rem', fontSize: '0.72rem' }}>
        <span style={{ fontWeight: 600 }}>🌐 {t('browser.handoff_title')}</span>
        <span style={{ color: 'var(--tm-text-3)', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', flex: 1, minWidth: 0 }} title={snapshot?.url}>{snapshot?.url ?? '…'}</span>
      </div>
      {error && <div style={{ color: 'var(--tm-danger)', fontSize: '0.7rem', marginBottom: '0.3rem' }}>{error}</div>}
      <div style={{ border: '1px solid var(--tm-border)', borderRadius: '4px', overflow: 'hidden', background: '#fff', marginBottom: '0.45rem' }}>
        {snapshot?.image ? (
          <img
            ref={imgRef}
            src={snapshot.image}
            alt={t('browser.handoff_alt')}
            onClick={forwardClick}
            onWheel={forwardScroll}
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
