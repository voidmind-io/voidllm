import { CostLimitFields } from '../../components/features/CostLimitFields'
import { Input } from '../../components/ui/Input'
import type { LimitResults, LimitValues } from './keyForm'

export interface LimitFieldsProps {
  values: LimitValues
  results: LimitResults
  onChange: (field: keyof LimitValues, value: string) => void
  disabled: boolean
  storedDaily?: string
  storedMonthly?: string
}

/** The editable rate, token and cost limits of a key. */
export function LimitFields({ values, results, onChange, disabled, storedDaily, storedMonthly }: LimitFieldsProps) {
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
