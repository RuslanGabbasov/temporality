import { describe, expect, it } from 'vitest'
import type { WorkspaceCalendar } from '../kernelApi'
import {
  calendarPayload, credentialsVisible, draftFromCalendar, emptyCalendarDraft,
  type CalendarDraft,
} from './calendarForm'
import { browserTimeZone } from './timezones'

// The write-only password rule of §8.3 lives in calendarPayload: `password`
// omitted = unchanged, "" = clear, non-empty = replace — plus the per-provider
// field gating (ICS creds behind the opt-in, OAuth fields for EWS+OAuth2 only).

function draft(patch: Partial<CalendarDraft> = {}): CalendarDraft {
  return { ...emptyCalendarDraft(), name: 'Рабочий', url: 'https://cal.example.com/', ...patch }
}

const stored: WorkspaceCalendar = {
  id: 'c1', name: 'Рабочий', provider: 'caldav', url: 'https://cal.example.com/',
  username: 'me', auth_kind: 'basic', timezone: 'UTC', enabled: true,
  sync_interval_minutes: 15, last_sync_at: '2026-12-01T10:00:00Z', last_sync_error: null,
  has_password: true,
}

describe('calendarPayload', () => {
  it('create defaults: basic auth, the browser zone, 15 min interval, no credentials keys', () => {
    const payload = calendarPayload(draft())
    expect(payload).toEqual({
      name: 'Рабочий', provider: 'caldav', url: 'https://cal.example.com/',
      auth_kind: 'basic', timezone: browserTimeZone(), enabled: true, sync_interval_minutes: 15,
    })
    expect('password' in payload).toBe(false)
    expect('username' in payload).toBe(false)
  })

  it('a typed password replaces, the clear flag sends "", an untouched one is omitted', () => {
    expect(calendarPayload(draft({ password: 'secret' })).password).toBe('secret')
    expect(calendarPayload(draft({ password: '', clearPassword: true })).password).toBe('')
    // Edit semantics (has_password): empty input + no clear = unchanged → the
    // key must be absent, not empty.
    const unchanged = calendarPayload(draft({ password: '', clearPassword: false }))
    expect('password' in unchanged).toBe(false)
  })

  it('ICS hides credentials by default and sends them only after the opt-in', () => {
    const hidden = draft({ provider: 'ics', username: 'me', password: 'secret' })
    expect(credentialsVisible(hidden)).toBe(false)
    const payload = calendarPayload(hidden)
    expect('username' in payload).toBe(false)
    expect('password' in payload).toBe(false)

    const shown = calendarPayload({ ...hidden, icsAuth: true })
    expect(shown.username).toBe('me')
    expect(shown.password).toBe('secret')
  })

  it('OAuth fields ride along only for EWS + OAuth2', () => {
    const oauth = calendarPayload(draft({ provider: 'ews', authKind: 'oauth2', oauthTenant: 'tid', oauthClientId: 'cid' }))
    expect(oauth.auth_kind).toBe('oauth2')
    expect(oauth.oauth_tenant).toBe('tid')
    expect(oauth.oauth_client_id).toBe('cid')

    const basic = calendarPayload(draft({ provider: 'ews', authKind: 'basic', oauthTenant: 'tid', oauthClientId: 'cid' }))
    expect(basic.auth_kind).toBe('basic')
    expect('oauth_tenant' in basic).toBe(false)
    expect('oauth_client_id' in basic).toBe(false)

    const caldav = calendarPayload(draft({ provider: 'caldav', oauthTenant: 'tid', oauthClientId: 'cid' }))
    expect(caldav.auth_kind).toBe('basic')
    expect('oauth_tenant' in caldav).toBe(false)
  })

  it('an empty timezone falls back to the browser zone; the interval clamps to ≥1 minute', () => {
    expect(calendarPayload(draft({ timezone: '  ' })).timezone).toBe(browserTimeZone())
    expect(calendarPayload(draft({ timezone: 'Asia/Yekaterinburg' })).timezone).toBe('Asia/Yekaterinburg')
    expect(emptyCalendarDraft().timezone).toBe(browserTimeZone())
    expect(calendarPayload(draft({ syncIntervalMinutes: 0 })).sync_interval_minutes).toBe(15)
    expect(calendarPayload(draft({ syncIntervalMinutes: 30 })).sync_interval_minutes).toBe(30)
  })
})

describe('draftFromCalendar', () => {
  it('never round-trips the password: empty input = unchanged', () => {
    const d = draftFromCalendar(stored)
    expect(d.password).toBe('')
    expect(d.clearPassword).toBe(false)
    expect(d.username).toBe('me')
    expect(d.syncIntervalMinutes).toBe(15)
    expect(d.icsAuth).toBe(false)
  })

  it('shows ICS credentials again when they are configured', () => {
    const ics: WorkspaceCalendar = { ...stored, provider: 'ics', has_password: true }
    expect(draftFromCalendar(ics).icsAuth).toBe(true)
    const anonymous: WorkspaceCalendar = { ...stored, provider: 'ics', username: '', has_password: false }
    expect(draftFromCalendar(anonymous).icsAuth).toBe(false)
  })
})
