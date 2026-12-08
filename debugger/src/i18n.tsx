import { createContext, useContext, useState, useCallback, type ReactNode } from 'react'
import { pluralT } from '@temporality/ui-core'
export { pluralT }
import { DEFAULT_LOCALE, LOCALES, isLocale, localeFromTag, type Locale } from './locales'

interface I18nContextValue {
  locale: Locale
  setLocale: (l: Locale) => void
  t: (key: string, vars?: Record<string, string>) => string
}

const LOCALE_STORAGE_KEY = 'temporality_locale'

function getInitialLocale(): Locale {
  const stored = localStorage.getItem(LOCALE_STORAGE_KEY)
  if (isLocale(stored)) return stored
  return localeFromTag(navigator.language)
}

const I18nContext = createContext<I18nContextValue>({
  locale: DEFAULT_LOCALE,
  setLocale: () => {},
  t: (key) => key,
})

export function I18nProvider({ children }: { children: ReactNode }) {
  const [locale, setLocaleState] = useState<Locale>(getInitialLocale)

  const setLocale = useCallback((l: Locale) => {
    setLocaleState(l)
    localStorage.setItem(LOCALE_STORAGE_KEY, l)
  }, [])

  const t = useCallback((key: string, vars?: Record<string, string>) => {
    let text = LOCALES[locale].messages[key] ?? LOCALES[DEFAULT_LOCALE].messages[key] ?? key
    if (vars) {
      Object.entries(vars).forEach(([k, v]) => {
        text = text.replace(`{{${k}}}`, v)
      })
    }
    return text
  }, [locale])

  return <I18nContext.Provider value={{ locale, setLocale, t }}>{children}</I18nContext.Provider>
}

export function useI18n() {
  return useContext(I18nContext)
}

export function useT() {
  return useI18n().t
}

/** Pick a plural form for the locale: English one/other, Russian
 * one/few/many. Keys follow the {{key}}_one/_few/_other convention. */
/** The UI culture for Intl formatting (dates, numbers): the stored locale
 *  (temporality_locale), falling back to the browser tag — the same
 *  resolution getInitialLocale uses. Pure formatters (timeHint and friends)
 *  call this instead of relying on the browser default, so a Russian UI
 *  never renders «Fri, Nov 6» in a Russian browser. */
export function uiLocale(): string {
  try {
    const stored = localStorage.getItem(LOCALE_STORAGE_KEY)
    if (isLocale(stored)) return stored
  } catch { /* private mode */ }
  return typeof navigator !== 'undefined' && navigator.language ? navigator.language : DEFAULT_LOCALE
}

export { LOCALES } from './locales'
export type { Locale }
