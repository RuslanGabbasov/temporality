import type { CalendarAuthKind, CalendarProvider, WorkspaceCalendar, WorkspaceCalendarInput } from '../kernelApi'
import { browserTimeZone } from './timezones'

// Add/Edit calendar connection dialog state → API payload (audit §8.3).
// Pure and unit-tested: the write-only password rule lives here —
// `password` omitted = unchanged, "" = clear, non-empty = replace.

export interface CalendarDraft {
  name: string
  provider: CalendarProvider | string
  url: string
  username: string
  password: string
  /** «Очистить пароль» (edit only): send `password: ""` even though the input
   *  stays empty. */
  clearPassword: boolean
  authKind: CalendarAuthKind | string
  oauthTenant: string
  oauthClientId: string
  timezone: string
  enabled: boolean
  syncIntervalMinutes: number
  /** ICS credentials are optional — hidden behind an opt-in checkbox. */
  icsAuth: boolean
}

export function emptyCalendarDraft(): CalendarDraft {
  return {
    name: '', provider: 'caldav', url: '', username: '', password: '', clearPassword: false,
    authKind: 'basic', oauthTenant: '', oauthClientId: '', timezone: browserTimeZone(), enabled: true,
    syncIntervalMinutes: 15, icsAuth: false,
  }
}

/** Prefill from a stored connection: the password never round-trips
 *  (has_password), so the input starts empty = «unchanged». */
export function draftFromCalendar(cal: WorkspaceCalendar): CalendarDraft {
  return {
    name: cal.name ?? '',
    provider: cal.provider ?? 'caldav',
    url: cal.url ?? '',
    username: cal.username ?? '',
    password: '',
    clearPassword: false,
    authKind: cal.auth_kind ?? 'basic',
    oauthTenant: cal.oauth_tenant ?? '',
    oauthClientId: cal.oauth_client_id ?? '',
    timezone: cal.timezone || browserTimeZone(),
    enabled: cal.enabled !== false,
    syncIntervalMinutes: cal.sync_interval_minutes || 15,
    // ICS with stored credentials shows them again — otherwise the opt-in
    // checkbox stays unchecked and the credentials stay hidden.
    icsAuth: cal.provider === 'ics' && !!(cal.username || cal.has_password),
  }
}

/** Credentials UI visibility: CalDAV/EWS always, ICS only after the opt-in. */
export function credentialsVisible(draft: CalendarDraft): boolean {
  return draft.provider !== 'ics' || draft.icsAuth
}

/** POST /v1/dashboard/calendars body — also the PATCH body (partial by
 *  contract) and the optional pre-save {id}/test body. The password follows
 *  the write-only rule: omitted = unchanged, "" = clear, non-empty = replace.
 *  OAuth fields ride along only for EWS + OAuth2; ICS without the opt-in sends
 *  no credentials at all. */
export function calendarPayload(draft: CalendarDraft): WorkspaceCalendarInput {
  const provider: CalendarProvider | string = draft.provider
  const authKind: CalendarAuthKind | string = provider === 'ews' ? draft.authKind : 'basic'
  const payload: WorkspaceCalendarInput = {
    name: draft.name.trim(),
    provider,
    url: draft.url.trim(),
    auth_kind: authKind,
    timezone: draft.timezone.trim() || browserTimeZone(),
    enabled: draft.enabled !== false,
    sync_interval_minutes: Math.max(1, Math.round(Number(draft.syncIntervalMinutes) || 15)),
  }
  if (credentialsVisible(draft)) {
    const username = draft.username.trim()
    if (username) payload.username = username
    if (draft.password !== '') payload.password = draft.password
    else if (draft.clearPassword) payload.password = ''
  }
  if (provider === 'ews' && authKind === 'oauth2') {
    const tenant = draft.oauthTenant.trim()
    const clientID = draft.oauthClientId.trim()
    if (tenant) payload.oauth_tenant = tenant
    if (clientID) payload.oauth_client_id = clientID
  }
  return payload
}
