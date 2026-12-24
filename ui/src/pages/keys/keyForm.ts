import type { APIKeyResponse, CreateAPIKeyParams } from '../../hooks/useAPIKeys'
import { costLimitToInput, decimalEquals, effectiveMoneyInput, parseLimitInput } from '../../lib/utils'

export interface LimitValues {
  dailyTokens: string
  monthlyTokens: string
  dailyCost: string
  monthlyCost: string
  requestsPerMinute: string
  tokensPerMinute: string
  requestsPerDay: string
}

export interface EditValues extends LimitValues {
  name: string
  /** 'keep' or one of the relative durations. */
  expiresIn: string
}

export interface CreateValues extends LimitValues {
  name: string
  keyType: string
  teamId: string
  serviceAccountId: string
  expiresIn: string
  restrictModels: boolean
  models: string[]
}

export const EMPTY_LIMITS: LimitValues = {
  dailyTokens: '',
  monthlyTokens: '',
  dailyCost: '',
  monthlyCost: '',
  requestsPerMinute: '',
  tokensPerMinute: '',
  requestsPerDay: '',
}

export const EMPTY_CREATE: CreateValues = {
  ...EMPTY_LIMITS,
  name: '',
  keyType: 'user_key',
  teamId: '',
  serviceAccountId: '',
  expiresIn: '90d',
  restrictModels: false,
  models: [],
}

export const KEY_TYPE_OPTIONS = [
  { value: 'user_key', label: 'User Key' },
  { value: 'team_key', label: 'Team Key' },
  { value: 'sa_key', label: 'Service Account' },
]

const DURATION_DAYS: Record<string, number> = { '30d': 30, '90d': 90, '1y': 365 }
const DURATION_LABELS: Record<string, string> = { '30d': '30 days', '90d': '90 days', '1y': '1 year' }

export const CREATE_EXPIRY_OPTIONS = [
  ...Object.entries(DURATION_LABELS).map(([value, label]) => ({ value, label })),
  { value: 'never', label: 'Never' },
]

export function expiresAtFromOption(option: string, now: number = Date.now()): string | undefined {
  const days = DURATION_DAYS[option]
  return days === undefined ? undefined : new Date(now + days * 86_400_000).toISOString()
}

/** Whether choosing the option would move an existing expiry later. */
function extendsExpiry(option: string, current: string | null | undefined, now: number): boolean {
  const next = expiresAtFromOption(option, now)
  return !!current && next !== undefined && Date.parse(next) > Date.parse(current)
}

/**
 * The expiry choices the API accepts from the caller. It cannot remove an
 * expiry, and below org admin it can only be moved earlier.
 */
export function editExpiryOptions(current: string | null | undefined, orgAdmin: boolean, now: number) {
  return [
    { value: 'keep', label: current ? 'Keep current' : 'Keep current (never)' },
    ...Object.entries(DURATION_LABELS)
      .filter(([value]) => orgAdmin || !extendsExpiry(value, current, now))
      .map(([value, label]) => ({ value, label: `${label} from now` })),
  ]
}

export function parseLimits(
  values: LimitValues,
  costOpen: boolean,
  stored?: Pick<APIKeyResponse, 'daily_cost_limit' | 'monthly_cost_limit'>,
) {
  return {
    dailyTokens: parseLimitInput(values.dailyTokens),
    monthlyTokens: parseLimitInput(values.monthlyTokens),
    dailyCost: effectiveMoneyInput(values.dailyCost, costOpen, stored?.daily_cost_limit),
    monthlyCost: effectiveMoneyInput(values.monthlyCost, costOpen, stored?.monthly_cost_limit),
    requestsPerMinute: parseLimitInput(values.requestsPerMinute),
    tokensPerMinute: parseLimitInput(values.tokensPerMinute),
    requestsPerDay: parseLimitInput(values.requestsPerDay),
  }
}

export type LimitResults = ReturnType<typeof parseLimits>

export function limitErrorCount(results: LimitResults): number {
  return Object.values(results).filter((r) => r.error).length
}

export interface CreateContext {
  orgAdmin: boolean
  costOpen: boolean
  userId: string | undefined
  teamCount: number
}

export interface CreateErrors {
  name?: string
  team?: string
  serviceAccount?: string
  models?: string
}

export function validateCreate(values: CreateValues, { orgAdmin, userId, teamCount }: CreateContext): CreateErrors {
  const errors: CreateErrors = {}
  if (!values.name.trim()) errors.name = 'Name is required'
  if (values.keyType === 'user_key' && teamCount > 1 && !values.teamId) errors.team = 'Select a team for this key'
  if (values.keyType === 'team_key' && !values.teamId) errors.team = 'Team is required'
  if (values.keyType === 'sa_key' && !values.serviceAccountId) errors.serviceAccount = 'Service account is required'
  if (values.keyType === 'user_key' && !userId) errors.name ??= 'Your account is still loading'
  if (orgAdmin && values.restrictModels && values.models.length === 0) {
    errors.models = 'Select at least one model, or turn off "Restrict models".'
  }
  return errors
}

/** The request body; limits are sent only when filled in, and only by org admins. */
export function buildCreate(values: CreateValues, { orgAdmin, costOpen, userId }: CreateContext): CreateAPIKeyParams {
  const params: CreateAPIKeyParams = {
    name: values.name.trim(),
    key_type: values.keyType,
    expires_at: expiresAtFromOption(values.expiresIn),
    ...(values.keyType === 'user_key' ? { user_id: userId } : {}),
    ...(values.keyType === 'team_key' && values.teamId ? { team_id: values.teamId } : {}),
    ...(values.keyType === 'sa_key' && values.serviceAccountId
      ? { service_account_id: values.serviceAccountId }
      : {}),
  }
  if (!orgAdmin) return params
  const parsed = parseLimits(values, costOpen)
  if (values.dailyTokens.trim()) params.daily_token_limit = parsed.dailyTokens.value
  if (values.monthlyTokens.trim()) params.monthly_token_limit = parsed.monthlyTokens.value
  if (costOpen && values.dailyCost.trim()) params.daily_cost_limit = parsed.dailyCost.value
  if (costOpen && values.monthlyCost.trim()) params.monthly_cost_limit = parsed.monthlyCost.value
  if (values.requestsPerMinute.trim()) params.requests_per_minute = parsed.requestsPerMinute.value
  if (values.tokensPerMinute.trim()) params.tokens_per_minute = parsed.tokensPerMinute.value
  if (values.requestsPerDay.trim()) params.requests_per_day = parsed.requestsPerDay.value
  return params
}

function limitToInput(stored: number): string {
  return stored > 0 ? String(stored) : ''
}

export function valuesFromKey(key: APIKeyResponse): EditValues {
  return {
    name: key.name,
    expiresIn: 'keep',
    dailyTokens: limitToInput(key.daily_token_limit),
    monthlyTokens: limitToInput(key.monthly_token_limit),
    dailyCost: costLimitToInput(key.daily_cost_limit),
    monthlyCost: costLimitToInput(key.monthly_cost_limit),
    requestsPerMinute: limitToInput(key.requests_per_minute),
    tokensPerMinute: limitToInput(key.tokens_per_minute),
    requestsPerDay: limitToInput(key.requests_per_day),
  }
}

export function changedFields(values: EditValues, key: APIKeyResponse): number {
  const before = valuesFromKey(key)
  return (Object.keys(values) as (keyof EditValues)[]).filter((f) => values[f] !== before[f]).length
}

/** Takes the server's new value for every field the user has not touched. */
export function mergeValues(values: EditValues, before: EditValues, after: EditValues): EditValues {
  const merged = { ...values }
  for (const field of Object.keys(values) as (keyof EditValues)[]) {
    if (values[field] === before[field]) merged[field] = after[field]
  }
  return merged
}

export interface EditErrors {
  name?: string
  expiresIn?: string
}

export function validateEdit(values: EditValues, key: APIKeyResponse, orgAdmin: boolean): EditErrors {
  const errors: EditErrors = {}
  if (!values.name.trim()) errors.name = 'Name is required'
  if (!orgAdmin && extendsExpiry(values.expiresIn, key.expires_at, Date.now())) {
    errors.expiresIn = 'Only an administrator can extend the expiry'
  }
  return errors
}

/** Only the fields that change; limit fields only for org admins. */
export function buildPatch(
  values: EditValues,
  key: APIKeyResponse,
  { orgAdmin, costOpen }: { orgAdmin: boolean; costOpen: boolean },
): Record<string, unknown> {
  const params: Record<string, unknown> = {}
  const name = values.name.trim()
  if (name !== key.name) params.name = name
  const expiresAt = expiresAtFromOption(values.expiresIn)
  if (expiresAt !== undefined) params.expires_at = expiresAt
  if (!orgAdmin) return params

  const parsed = parseLimits(values, costOpen, key)
  if (parsed.dailyTokens.value !== key.daily_token_limit) params.daily_token_limit = parsed.dailyTokens.value
  if (parsed.monthlyTokens.value !== key.monthly_token_limit) params.monthly_token_limit = parsed.monthlyTokens.value
  if (!decimalEquals(parsed.dailyCost.value, key.daily_cost_limit)) params.daily_cost_limit = parsed.dailyCost.value
  if (!decimalEquals(parsed.monthlyCost.value, key.monthly_cost_limit)) {
    params.monthly_cost_limit = parsed.monthlyCost.value
  }
  if (parsed.requestsPerMinute.value !== key.requests_per_minute) {
    params.requests_per_minute = parsed.requestsPerMinute.value
  }
  if (parsed.tokensPerMinute.value !== key.tokens_per_minute) {
    params.tokens_per_minute = parsed.tokensPerMinute.value
  }
  if (parsed.requestsPerDay.value !== key.requests_per_day) params.requests_per_day = parsed.requestsPerDay.value
  return params
}
