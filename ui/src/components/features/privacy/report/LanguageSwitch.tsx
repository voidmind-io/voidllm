// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { Button } from '../../../ui/Button'
import { LANGUAGES, messages } from './locale'
import type { Language } from './locale'

/** Each language names itself. */
const NAMES: Record<Language, string> = { en: 'English', de: 'Deutsch' }

export interface LanguageSwitchProps {
  language: Language
  onChange: (language: Language) => void
}

export function LanguageSwitch({ language, onChange }: LanguageSwitchProps) {
  return (
    <div role="group" aria-label={messages[language].page.language} className="flex gap-2 print:hidden">
      {LANGUAGES.map((option) => (
        <Button
          key={option}
          size="sm"
          lang={option}
          variant={option === language ? 'primary' : 'secondary'}
          aria-pressed={option === language}
          onClick={() => onChange(option)}
        >
          {NAMES[option]}
        </Button>
      ))}
    </div>
  )
}
