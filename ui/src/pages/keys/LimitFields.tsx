import { CostLimitFields } from '../../components/features/CostLimitFields'
import { Button } from '../../components/ui/Button'
import { Input } from '../../components/ui/Input'
import { useLicense } from '../../hooks/useLicense'
import { costLimitToInput } from '../../lib/utils'
import type { LimitResults, LimitValues } from './keyForm'

export interface LimitFieldsProps {
  values: LimitValues
  results: LimitResults
  onChange: (field: keyof LimitValues, value: string) => void
  disabled: boolean
  costOpen: boolean
  storedDaily?: string
  storedMonthly?: string
}

/** The editable rate, token and cost limits of a key. */
export function LimitFields({ values, results, onChange, disabled, costOpen, storedDaily, storedMonthly }: LimitFieldsProps) {
  const number = (field: keyof LimitValues, label: string, description?: string) => (
    <Input
      label={label}
      type="number"
      value={values[field]}
      onChange={(e) => onChange(field, e.target.value)}
      placeholder="0 = unlimited"
      description={description}
      error={results[field].error}
      disabled={disabled}
    />
  )
  const { data: license } = useLicense()
  // Without a license the cost fields are locked, but a stored limit can still be removed.
  const removal = (field: 'dailyCost' | 'monthlyCost', stored: string | undefined, label: string) => {
    // A value typed for a new key before the license lapsed; the locked field cannot be emptied.
    if (!costOpen && results[field].error) {
      return (
        <>
          <p role="alert" tabIndex={-1} data-invalid className="text-xs text-error">
            {results[field].error}
          </p>
          <Button variant="secondary" size="sm" onClick={() => onChange(field, '')} disabled={disabled}>
            Remove {label} cost limit
          </Button>
        </>
      )
    }
    // Not while the license is still loading, when everything counts as locked.
    if (!license || costOpen || costLimitToInput(stored) === '') return null
    return values[field] === '' ? (
      <p className="text-xs text-warning">The {label} cost limit is removed when you save.</p>
    ) : (
      <Button variant="secondary" size="sm" onClick={() => onChange(field, '')} disabled={disabled}>
        Remove {label} cost limit
      </Button>
    )
  }
  return (
    <>
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        {number('dailyTokens', 'Daily Token Limit')}
        {number('monthlyTokens', 'Monthly Token Limit')}
      </div>
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <CostLimitFields
          dailyValue={values.dailyCost}
          monthlyValue={values.monthlyCost}
          onDailyChange={(v) => onChange('dailyCost', v)}
          onMonthlyChange={(v) => onChange('monthlyCost', v)}
          disabled={disabled}
          storedDaily={storedDaily}
          storedMonthly={storedMonthly}
        />
      </div>
      <div className="flex flex-wrap items-center gap-3 empty:hidden">
        {removal('dailyCost', storedDaily, 'daily')}
        {removal('monthlyCost', storedMonthly, 'monthly')}
      </div>
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        {number('requestsPerMinute', 'Requests per Minute')}
        {number(
          'tokensPerMinute',
          'Tokens / minute',
          'Burst limit on tokens per minute (prompt-cache reads are not counted). 0 = unlimited.',
        )}
        {number('requestsPerDay', 'Requests per Day')}
      </div>
    </>
  )
}
