// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { useState } from 'react'
import { REPORT_PRESETS, validateDates } from '../../../../lib/reportPeriod'
import type { DateErrors, ReportPeriod } from '../../../../lib/reportPeriod'
import { Button } from '../../../ui/Button'
import { Input } from '../../../ui/Input'
import { useReportLanguage } from './locale'

export interface PeriodPickerProps {
  /** The dates and preset of the URL, valid or not. */
  params: URLSearchParams
  period: ReportPeriod | null
  onChange: (query: Record<string, string>) => void
}

/** Presets and a free range of UTC days. Remount it when the URL changes. */
export function PeriodPicker({ params, period, onChange }: PeriodPickerProps) {
  const t = useReportLanguage()
  const [from, setFrom] = useState(params.get('from') ?? '')
  const [to, setTo] = useState(params.get('to') ?? '')
  // A URL with unusable dates says why right away.
  const [errors, setErrors] = useState<DateErrors>(() =>
    params.has('from') || params.has('to') ? validateDates(params.get('from') ?? '', params.get('to') ?? '') : {},
  )

  function apply() {
    const found = validateDates(from, to)
    setErrors(found)
    if (found.from === undefined && found.to === undefined) onChange({ from, to })
  }

  const onEnter = (e: React.KeyboardEvent) => {
    if (e.key === 'Enter') apply()
  }

  return (
    <div className="space-y-3">
      <div role="group" aria-label={t.picker.label} className="flex flex-wrap gap-2">
        {REPORT_PRESETS.map((range) => {
          const selected = period?.kind === 'preset' && period.range === range
          return (
            <Button
              key={range}
              size="sm"
              variant={selected ? 'primary' : 'secondary'}
              aria-pressed={selected}
              onClick={() => onChange({ range })}
            >
              {t.picker.presets[range]}
            </Button>
          )
        })}
      </div>
      <div className="flex flex-wrap items-start gap-3">
        <div className="w-36">
          <Input
            type="date"
            label={t.picker.from}
            value={from}
            error={errors.from && t.picker.error('from', errors.from)}
            onChange={(e) => setFrom(e.target.value)}
            onKeyDown={onEnter}
          />
        </div>
        <div className="w-36">
          <Input
            type="date"
            label={t.picker.to}
            value={to}
            error={errors.to && t.picker.error('to', errors.to)}
            onChange={(e) => setTo(e.target.value)}
            onKeyDown={onEnter}
          />
        </div>
        <Button variant="secondary" className="mt-6.5" onClick={apply}>
          {t.picker.apply}
        </Button>
      </div>
      {period === null && !params.has('from') && !params.has('to') && (
        <p role="alert" className="text-sm text-error">
          {t.picker.unknown}
        </p>
      )}
    </div>
  )
}
