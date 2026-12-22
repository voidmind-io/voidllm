import { createContext, useContext } from 'react'
import { useSearchParams } from 'react-router-dom'
import { de } from './de'
import { en } from './en'
import type { ReportMessages } from './en'
import { LANGUAGES } from './keys'
import type { Language } from './keys'

export { LANGUAGES }
export type { Language, ReportMessages }

/** The texts of the report by language. */
export const messages: Record<Language, ReportMessages> = { en, de }

/** Query parameter that keeps a chosen language. */
export const LANGUAGE_PARAM = 'lang'

/** The language of the URL, or else the one the browser prefers. */
export function reportLanguage(param: string | null, preferred: string): Language {
  const chosen = LANGUAGES.find((language) => language === param)
  return chosen ?? (preferred.toLowerCase().startsWith('de') ? 'de' : 'en')
}

/** The texts of the report page in the language of its address. */
export function useReportLanguage(): ReportMessages {
  const [params] = useSearchParams()
  return messages[reportLanguage(params.get(LANGUAGE_PARAM), navigator.languages[0] ?? navigator.language)]
}

/** Hands the texts down to the parts of the report. */
export const ReportTexts = createContext<ReportMessages>(en)

export const useReportTexts = () => useContext(ReportTexts)
