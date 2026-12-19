import ja from './i18n.ja.json'

export type Locale = 'ja' | 'en'

const STORAGE_KEY = 'nexora-locale'
const jaStrings = ja as Record<string, string>

function detectLocale(): Locale {
  try {
    const saved = window.localStorage.getItem(STORAGE_KEY)
    if (saved === 'ja' || saved === 'en') return saved
  } catch {
    // ignore storage access failures
  }
  const language = typeof navigator !== 'undefined' ? (navigator.language || '').toLowerCase() : ''
  return language.startsWith('ja') ? 'ja' : 'en'
}

let currentLocale: Locale = typeof window !== 'undefined' ? detectLocale() : 'en'

export function getLocale(): Locale {
  return currentLocale
}

export function initI18n(): void {
  if (typeof document !== 'undefined') {
    document.documentElement.lang = currentLocale
  }
}

export function setLocale(locale: Locale): void {
  currentLocale = locale
  try {
    window.localStorage.setItem(STORAGE_KEY, locale)
  } catch {
    // ignore storage access failures
  }
  if (typeof document !== 'undefined') {
    document.documentElement.lang = locale
  }
}

export function toggleLocale(): void {
  setLocale(currentLocale === 'ja' ? 'en' : 'ja')
  window.location.reload()
}

export function t(key: string, vars?: Record<string, string | number>): string {
  let text = currentLocale === 'ja' ? (jaStrings[key] ?? key) : key
  if (vars) {
    for (const [name, value] of Object.entries(vars)) {
      text = text.replaceAll(`{${name}}`, String(value))
    }
  }
  return text
}
