// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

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

const supported = (tag: string) => LANGUAGES.find((language) => language === tag.toLowerCase())

/**
 * The language of the URL, or else the first of the browser's preferred
 * languages that the report is written in, or else English.
 */
export function reportLanguage(param: string | null, preferred: readonly string[]): Language {
  const chosen = supported(param ?? '')
  if (chosen) return chosen
  for (const tag of preferred) {
    const language = supported(tag.split('-')[0])
    if (language) return language
  }
  return 'en'
}

/** The texts of the report page in the language of its address. */
export function useReportLanguage(): ReportMessages {
  const [params] = useSearchParams()
  return messages[reportLanguage(params.get(LANGUAGE_PARAM), navigator.languages)]
}

/** Hands the texts down to the parts of the report. */
export const ReportTexts = createContext<ReportMessages>(en)

export const useReportTexts = () => useContext(ReportTexts)
