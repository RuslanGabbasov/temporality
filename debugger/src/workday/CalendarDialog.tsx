import { useCallback, useState, type CSSProperties } from 'react'
import { CheckmarkOutline, Plug } from '@carbon/icons-react'
import AppModal from '../Modal'
import {
  CALENDAR_PRE_SAVE_ID, createWorkCalendar, testWorkCalendar, updateWorkCalendar,
  type CalendarTestResult, type WorkspaceCalendar,
} from '../kernelApi'
import { useT } from '../i18n'
import {
  calendarPayload, credentialsVisible, draftFromCalendar, emptyCalendarDraft,
  type CalendarDraft,
} from './calendarForm'
import { inputStyle, linkStyle, mutedStyle } from './styles'
import { isUnknownTimezone, timezoneLabel, timezoneOptions } from './timezones'

// Подключение календаря (ТЗ §8.3/§8.5): the add/edit dialog — provider radio
// (CalDAV / Exchange (EWS) / ICS-подписка) with per-provider fields, OAuth2
// tenant/client for EWS, write-only password semantics («пароль сохранён»
// placeholder + «Очистить пароль»), timezone / sync interval and the
// «Проверить подключение» check (pre-save, the result renders inline).

const PROVIDERS = ['caldav', 'ews', 'ics'] as const

const URL_PLACEHOLDER_KEY: Record<string, string> = {
  caldav: 'workday.cal_url_caldav_hint',
  ews: 'workday.cal_url_ews_hint',
  ics: 'workday.cal_url_ics_hint',
}

const labelStyle: CSSProperties = { display: 'flex', flexDirection: 'column', gap: '0.22rem', fontSize: '0.78rem', color: 'var(--tm-text-2)' }

const actionButtonStyle: CSSProperties = {
  fontSize: '0.78rem', padding: '0.35rem 0.85rem', borderRadius: 6, cursor: 'pointer',
  border: '1px solid var(--tm-border)', background: 'var(--tm-raised)', color: 'var(--tm-text)',
}

const primaryButtonStyle: CSSProperties = {
  ...actionButtonStyle, border: 'none', background: 'var(--tm-teal, #4fbdba)', color: 'var(--tm-white)', fontWeight: 600,
}

export default function CalendarDialog({ calendar, onClose, onSaved }: {
  /** null = add; a row = edit (prefilled). */
  calendar: WorkspaceCalendar | null
  onClose: () => void
  onSaved: () => void
}) {
  const t = useT()
  const [draft, setDraft] = useState<CalendarDraft>(() => (calendar ? draftFromCalendar(calendar) : emptyCalendarDraft()))
  const [testResult, setTestResult] = useState<CalendarTestResult | null>(null)
  const [testing, setTesting] = useState(false)
  const [saving, setSaving] = useState(false)
  const [saveError, setSaveError] = useState('')

  const set = useCallback(<K extends keyof CalendarDraft>(key: K, value: CalendarDraft[K]) => {
    setDraft((prev) => ({ ...prev, [key]: value }))
    setTestResult(null)
  }, [])

  const credsVisible = credentialsVisible(draft)
  const oauthVisible = draft.provider === 'ews' && draft.authKind === 'oauth2'
  const canSave = draft.name.trim() !== '' && draft.url.trim() !== ''
  // The stored zone leads the list even when it is not among the common ones;
  // a zone unknown to Intl is kept so an edit never silently replaces it.
  const timezoneOpts = timezoneOptions([draft.timezone])
  const timezoneKnown = !isUnknownTimezone(draft.timezone)

  const runTest = useCallback(async () => {
    setTesting(true)
    setTestResult(null)
    try {
      const result = await testWorkCalendar(calendar?.id ?? CALENDAR_PRE_SAVE_ID, calendarPayload(draft))
      setTestResult(result)
    } catch (e) {
      setTestResult({ ok: false, message: e instanceof Error ? e.message : String(e), sample: 0 })
    } finally {
      setTesting(false)
    }
  }, [calendar, draft])

  const save = useCallback(async () => {
    setSaving(true)
    setSaveError('')
    try {
      const payload = calendarPayload(draft)
      if (calendar) await updateWorkCalendar(calendar.id, payload)
      else await createWorkCalendar(payload)
      onSaved()
    } catch (e) {
      // The dialog stays open with the draft intact for a retry.
      setSaveError(e instanceof Error ? e.message : String(e))
    } finally {
      setSaving(false)
    }
  }, [calendar, draft, onSaved])

  return (
    <AppModal onClose={onClose} panelStyle={{ width: '520px' }}>
      <h2 style={{ margin: 0, fontSize: '1rem', fontWeight: 600 }}>
        {calendar ? t('workday.cal_dialog_edit') : t('workday.cal_dialog_add')}
      </h2>

      <div style={{ display: 'flex', flexDirection: 'column', gap: '0.55rem', marginTop: '0.65rem' }}>
        <div style={{ display: 'flex', gap: '0.9rem', alignItems: 'center', flexWrap: 'wrap' }}>
          <span style={{ fontSize: '0.78rem', color: 'var(--tm-text-2)' }}>{t('workday.cal_provider')}</span>
          {PROVIDERS.map((provider) => (
            <label key={provider} style={{ display: 'inline-flex', alignItems: 'center', gap: '0.3rem', fontSize: '0.78rem', cursor: 'pointer' }}>
              <input
                type="radio"
                data-testid={`cal-provider-${provider}`}
                checked={draft.provider === provider}
                onChange={() => set('provider', provider)}
              />
              {t(`workday.cal_provider_${provider}`)}
            </label>
          ))}
        </div>

        <label style={labelStyle}>
          {t('workday.cal_field_name')}
          <input
            data-testid="cal-name"
            value={draft.name}
            onChange={(e) => set('name', e.target.value)}
            style={inputStyle}
          />
        </label>

        <label style={labelStyle}>
          {t('workday.cal_field_url')}
          <input
            data-testid="cal-url"
            value={draft.url}
            placeholder={t(URL_PLACEHOLDER_KEY[draft.provider] ?? 'workday.cal_url_caldav_hint')}
            onChange={(e) => set('url', e.target.value)}
            style={inputStyle}
          />
          {draft.provider === 'ics' && <span style={mutedStyle}>{t('workday.cal_url_ics_hint')}</span>}
        </label>

        {draft.provider === 'ics' && (
          <label style={{ display: 'inline-flex', alignItems: 'center', gap: '0.35rem', fontSize: '0.78rem', cursor: 'pointer' }}>
            <input
              type="checkbox"
              data-testid="cal-ics-auth"
              checked={draft.icsAuth}
              onChange={(e) => set('icsAuth', e.target.checked)}
            />
            {t('workday.cal_ics_auth')}
          </label>
        )}

        {credsVisible && (
          <>
            <label style={labelStyle}>
              {t('workday.cal_field_username')}
              <input
                data-testid="cal-username"
                value={draft.username}
                placeholder={draft.provider === 'ews' ? t('workday.cal_username_ews_hint') : undefined}
                onChange={(e) => set('username', e.target.value)}
                style={inputStyle}
              />
            </label>
            <label style={labelStyle}>
              {t('workday.cal_field_password')}
              <input
                type="password"
                data-testid="cal-password"
                value={draft.password}
                placeholder={calendar?.has_password ? t('workday.cal_password_saved') : undefined}
                disabled={draft.clearPassword}
                onChange={(e) => set('password', e.target.value)}
                style={inputStyle}
              />
              {calendar?.has_password && (
                <span style={mutedStyle} data-testid="cal-password-hint">{t('workday.cal_password_unchanged_hint')}</span>
              )}
            </label>
            {calendar?.has_password && (
              <label style={{ display: 'inline-flex', alignItems: 'center', gap: '0.35rem', fontSize: '0.78rem', cursor: 'pointer' }}>
                <input
                  type="checkbox"
                  data-testid="cal-password-clear"
                  checked={draft.clearPassword}
                  onChange={(e) => set('clearPassword', e.target.checked)}
                />
                {t('workday.cal_password_clear')}
              </label>
            )}
          </>
        )}

        {draft.provider === 'ews' && (
          <label style={labelStyle}>
            {t('workday.cal_field_auth_kind')}
            <select
              data-testid="cal-auth-kind"
              value={draft.authKind}
              onChange={(e) => set('authKind', e.target.value)}
              style={inputStyle}
            >
              <option value="basic">{t('workday.cal_auth_basic')}</option>
              <option value="ntlm">{t('workday.cal_auth_ntlm')}</option>
              <option value="oauth2">{t('workday.cal_auth_oauth2')}</option>
            </select>
          </label>
        )}

        {oauthVisible && (
          <>
            <label style={labelStyle}>
              {t('workday.cal_field_oauth_tenant')}
              <input
                data-testid="cal-oauth-tenant"
                value={draft.oauthTenant}
                onChange={(e) => set('oauthTenant', e.target.value)}
                style={inputStyle}
              />
            </label>
            <label style={labelStyle}>
              {t('workday.cal_field_oauth_client_id')}
              <input
                data-testid="cal-oauth-client-id"
                value={draft.oauthClientId}
                onChange={(e) => set('oauthClientId', e.target.value)}
                style={inputStyle}
              />
            </label>
          </>
        )}

        <div style={{ display: 'flex', gap: '0.75rem', flexWrap: 'wrap' }}>
          <label style={{ ...labelStyle, flex: 1, minWidth: '9rem' }}>
            {t('workday.cal_field_timezone')}
            <select
              data-testid="cal-timezone"
              value={timezoneKnown ? draft.timezone : ''}
              onChange={(e) => set('timezone', e.target.value)}
              style={inputStyle}
            >
              {!timezoneKnown && (
                <option value="" disabled>{t('workday.cal_timezone_unknown', { tz: draft.timezone })}</option>
              )}
              {timezoneOpts.map((opt) => (
                <option key={opt.name} value={opt.name}>{timezoneLabel(opt)}</option>
              ))}
            </select>
            <span style={mutedStyle}>{t('workday.cal_timezone_hint')}</span>
          </label>
          <label style={{ ...labelStyle, width: '8.5rem' }}>
            {t('workday.cal_field_interval')}
            <input
              type="number"
              min={1}
              step={1}
              data-testid="cal-interval"
              value={draft.syncIntervalMinutes}
              onChange={(e) => set('syncIntervalMinutes', Number(e.target.value))}
              style={inputStyle}
            />
          </label>
        </div>

        {/* «Проверить подключение» (§8.5): pre-save check, the result renders
            inline — green with the sample size, red with the message. */}
        <div>
          <button
            type="button"
            data-testid="cal-test"
            disabled={testing || draft.url.trim() === ''}
            onClick={() => void runTest()}
            style={{ ...actionButtonStyle, display: 'inline-flex', alignItems: 'center', gap: '0.35rem' }}
          >
            {testing ? <span className="spinner spinner-sm" /> : <Plug size={13} />}
            {t('workday.cal_test')}
          </button>
          {testResult && (
            <div
              data-testid="cal-test-result"
              data-ok={testResult.ok ? 'true' : 'false'}
              style={{
                marginTop: '0.4rem', padding: '0.35rem 0.55rem', borderRadius: 6, fontSize: '0.78rem',
                border: `1px solid ${testResult.ok ? 'var(--tm-success, #24a148)' : 'var(--tm-danger)'}`,
                color: testResult.ok ? 'var(--tm-success, #24a148)' : 'var(--tm-danger)',
              }}
            >
              <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.3rem', fontWeight: 600 }}>
                {testResult.ok && <CheckmarkOutline size={13} />}
                {testResult.ok ? t('workday.cal_test_ok') : t('workday.cal_test_failed')}
              </span>
              {testResult.message && <div data-testid="cal-test-message">{testResult.message}</div>}
              <div data-testid="cal-test-sample" style={{ opacity: 0.85 }}>
                {t('workday.cal_test_sample', { count: String(testResult.sample ?? 0) })}
              </div>
            </div>
          )}
        </div>
      </div>

      {saveError && (
        <div data-testid="cal-save-error" style={{ marginTop: '0.55rem', color: 'var(--tm-danger)', fontSize: '0.78rem' }}>
          {t('workday.error')}: {saveError}
        </div>
      )}

      <div className="form-actions" style={{ marginTop: '0.85rem' }}>
        <button type="button" data-testid="cal-cancel" onClick={onClose} style={actionButtonStyle}>
          {t('action.cancel')}
        </button>
        <button
          type="button"
          data-testid="cal-save"
          disabled={saving || !canSave}
          onClick={() => void save()}
          style={{ ...primaryButtonStyle, opacity: saving || !canSave ? 0.6 : 1 }}
        >
          {saving ? <span className="spinner spinner-sm" /> : t('action.save')}
        </button>
      </div>
    </AppModal>
  )
}
