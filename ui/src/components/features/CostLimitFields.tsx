import { Input } from '../ui/Input'
import { useCostLimitsAvailable } from '../../hooks/useCostLimitsAvailable'
import { useLicense } from '../../hooks/useLicense'
import { useMe } from '../../hooks/useMe'
import { useUnpricedModels } from '../../hooks/useBudgetStatus'
import { normalizeDecimal, parseMoneyInput } from '../../lib/utils'

function LockIcon() {
  return (
    <svg
      aria-hidden="true"
      className="h-3 w-3 shrink-0"
      fill="none"
      viewBox="0 0 24 24"
      stroke="currentColor"
      strokeWidth={2.5}
    >
      <path
        strokeLinecap="round"
        strokeLinejoin="round"
        d="M12 15v2m-6 4h12a2 2 0 002-2v-6a2 2 0 00-2-2H6a2 2 0 00-2 2v6a2 2 0 002 2zm10-10V7a4 4 0 00-8 0v4h8z"
      />
    </svg>
  )
}

/** How many models a note names before it counts the rest. */
const NAMED_MODELS = 5

function nameSome(names: string[]): string {
  const rest = names.length - NAMED_MODELS
  return rest > 0 ? `${names.slice(0, NAMED_MODELS).join(', ')} and ${rest} more` : names.join(', ')
}

function isConfigured(stored: string | undefined): boolean {
  return normalizeDecimal(stored) !== '0'
}

export interface CostLimitFieldsProps {
  /** Raw text of the daily cost limit field (empty = unlimited). */
  dailyValue: string
  monthlyValue: string
  onDailyChange: (value: string) => void
  onMonthlyChange: (value: string) => void
  /** Disables editing (e.g. missing permission or pending save). */
  disabled?: boolean
  /** Stored limits from the server, used for the "configured, not enforced" state. */
  storedDaily?: string
  storedMonthly?: string
}

/**
 * Daily and monthly cost limit inputs. Renders two grid cells plus full-width note rows,
 * so it must be placed inside a two column grid next to the token limit fields.
 */
export function CostLimitFields({
  dailyValue,
  monthlyValue,
  onDailyChange,
  onMonthlyChange,
  disabled = false,
  storedDaily,
  storedMonthly,
}: CostLimitFieldsProps) {
  const available = useCostLimitsAvailable()
  const { isLoading: licenseLoading } = useLicense()
  const { data: me } = useMe()
  const currency = me?.currency ?? 'USD'
  const { unpriced, catalogPriced } = useUnpricedModels()

  const dailyError = parseMoneyInput(dailyValue).error
  const monthlyError = parseMoneyInput(monthlyValue).error
  const locked = !available
  const notEnforced = locked && (isConfigured(storedDaily) || isConfigured(storedMonthly))

  return (
    <>
      <Input
        label={`Daily Cost Limit (${currency})`}
        type="text"
        inputMode="decimal"
        value={dailyValue}
        onChange={(e) => onDailyChange(e.target.value)}
        placeholder="0 = unlimited"
        description="0 or empty = unlimited"
        error={dailyError}
        disabled={disabled || locked}
      />
      <Input
        label={`Monthly Cost Limit (${currency})`}
        type="text"
        inputMode="decimal"
        value={monthlyValue}
        onChange={(e) => onMonthlyChange(e.target.value)}
        placeholder="0 = unlimited"
        description="0 or empty = unlimited"
        error={monthlyError}
        disabled={disabled || locked}
      />
      {locked && (
        <div className="sm:col-span-2 flex items-start gap-2 text-xs text-text-tertiary opacity-70">
          <span className="mt-0.5">
            <LockIcon />
          </span>
          <span>
            {licenseLoading
              ? 'Loading license...'
              : notEnforced
                ? 'Configured, not enforced without a Pro or Enterprise license'
                : 'Cost limits require a Pro or Enterprise license'}
          </span>
        </div>
      )}
      {unpriced.length > 0 && (
        <p className="sm:col-span-2 text-xs text-text-tertiary">
          Requests to these models count as 0 toward cost limits: {nameSome(unpriced)}
        </p>
      )}
      {catalogPriced.length > 0 && (
        <p className="sm:col-span-2 text-xs text-text-tertiary">
          Wildcard entries without a set price are priced per request from the official list prices: {catalogPriced.join(', ')}. A model the list does not cover is rejected while a cost limit applies.
        </p>
      )}
    </>
  )
}
