import type { APIKeyResponse, CreateAPIKeyParams } from '../../hooks/useAPIKeys'
import type { MeTeam } from '../../hooks/useMe'
import {
  costLimitToInput,
  decimalEquals,
  normalizeDecimal,
  parseLimitInput,
  parseMoneyInput,
  type MoneyInputResult,
} from '../../lib/utils'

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

const DURATION_DAYS: Record<string, number> = { '1d': 1, '7d': 7, '30d': 30, '90d': 90, '1y': 365 }
const DURATION_LABELS: Record<string, string> = { '30d': '30 days', '90d': '90 days', '1y': '1 year' }
/** Offered to shorten an expiry that the usual choices would all extend. */
const SHORT_LABELS: Record<string, string> = { '1d': '1 day', '7d': '7 days' }
const DAY_MS = 86_400_000

export const CREATE_EXPIRY_OPTIONS = [
  ...Object.entries(DURATION_LABELS).map(([value, label]) => ({ value, label })),
  { value: 'never', label: 'Never' },
]

export function expiresAtFromOption(option: string, now: number = Date.now()): string | undefined {
  const days = DURATION_DAYS[option]
  return days === undefined ? undefined : new Date(now + days * DAY_MS).toISOString()
}

/** Whether the timestamp would move an existing expiry later. */
function extendsExpiry(next: string | undefined, current: string | null | undefined): boolean {
  return !!current && next !== undefined && Date.parse(next) > Date.parse(current)
}

/**
 * The expiry choices the API accepts from the caller. It cannot remove an
 * expiry, and below org admin it can only be moved earlier.
 */
export function editExpiryOptions(current: string | null | undefined, orgAdmin: boolean, now: number) {
  const soon = !orgAdmin && !!current && Date.parse(current) - now < 30 * DAY_MS
  return [
    { value: 'keep', label: current ? 'Keep current' : 'Keep current (never)' },
    ...Object.entries({ ...(soon ? SHORT_LABELS : {}), ...DURATION_LABELS })
      .filter(([value]) => orgAdmin || !extendsExpiry(expiresAtFromOption(value, now), current))
      .map(([value, label]) => ({ value, label: `${label} from now` })),
  ]
}

/** The largest tokens per minute the API accepts. */
const MAX_TOKENS_PER_MINUTE = 1_000_000_000_000

function parseTokensPerMinute(input: string) {
  const result = parseLimitInput(input)
  return result.value > MAX_TOKENS_PER_MINUTE
    ? { value: 0, error: `Must be at most ${MAX_TOKENS_PER_MINUTE.toLocaleString()}` }
    : result
}

type StoredCosts = Pick<APIKeyResponse, 'daily_cost_limit' | 'monthly_cost_limit'>

/**
 * Without a license the stored value stays and the draft is ignored, except that
 * an emptied field removes the limit, which the API always accepts. A new key
 * has nothing stored, so there a typed value is an error and never left out
 * silently.
 */
function costInput(input: string, costOpen: boolean, stored: string | undefined, isNew: boolean): MoneyInputResult {
  if (costOpen) return parseMoneyInput(input)
  if (input.trim() === '') return { value: '0' }
  return isNew
    ? { value: '0', error: 'Cost limits require a Pro or Enterprise license. Remove this value to create the key.' }
    : { value: normalizeDecimal(stored) }
}

export function parseLimits(values: LimitValues, costOpen: boolean, stored?: StoredCosts) {
  return {
    dailyTokens: parseLimitInput(values.dailyTokens),
    monthlyTokens: parseLimitInput(values.monthlyTokens),
    dailyCost: costInput(values.dailyCost, costOpen, stored?.daily_cost_limit, !stored),
    monthlyCost: costInput(values.monthlyCost, costOpen, stored?.monthly_cost_limit, !stored),
    requestsPerMinute: parseLimitInput(values.requestsPerMinute),
    tokensPerMinute: parseTokensPerMinute(values.tokensPerMinute),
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
  /** The teams the caller, who owns a new user key, belongs to. */
  ownTeams: MeTeam[]
  /** The team the form showed or had chosen for a user key, even if the caller has left it since. */
  userTeam: MeTeam | null
  /** The caller chose to create the user key without a team. */
  noTeam: boolean
}

export interface CreateErrors {
  name?: string
  team?: string
  serviceAccount?: string
  models?: string
}

/**
 * Whether both answers name the same teams. Only the ids count: a renamed team
 * or a changed team role does not alter which team the key gets.
 */
export function sameTeams(a: MeTeam[], b: MeTeam[]): boolean {
  return a.length === b.length && a.every((team) => b.some((other) => other.team_id === team.team_id))
}

/** Whether the caller has left the team chosen for a user key. */
export function userTeamLost({ ownTeams, userTeam }: Pick<CreateContext, 'ownTeams' | 'userTeam'>): boolean {
  return userTeam !== null && !ownTeams.some((t) => t.team_id === userTeam.team_id)
}

export function validateCreate(values: CreateValues, context: CreateContext): CreateErrors {
  const { orgAdmin, userId, ownTeams, userTeam, noTeam } = context
  const errors: CreateErrors = {}
  if (!values.name.trim()) errors.name = 'Name is required'
  if (values.keyType === 'user_key') {
    if (userTeamLost(context)) {
      errors.team = `You are no longer a member of ${userTeam?.name}.${ownTeams.length > 0 ? ' Choose another team.' : ''}`
    } else if (ownTeams.length > 1 && !userTeam && !noTeam) {
      errors.team = 'Select a team for this key'
    }
  }
  if (values.keyType === 'team_key' && !values.teamId) errors.team = 'Team is required'
  if (values.keyType === 'sa_key' && !values.serviceAccountId) errors.serviceAccount = 'Service account is required'
  if (values.keyType === 'user_key' && !userId) errors.name ??= 'Your account is still loading'
  if (orgAdmin && values.restrictModels && values.models.length === 0) {
    errors.models = 'Select at least one model, or turn off "Restrict models".'
  }
  return errors
}

/** The request body; limits are sent only when filled in, and only by org admins. */
export function buildCreate(values: CreateValues, { orgAdmin, costOpen, userId, userTeam }: CreateContext): CreateAPIKeyParams {
  const params: CreateAPIKeyParams = {
    name: values.name.trim(),
    key_type: values.keyType,
    expires_at: expiresAtFromOption(values.expiresIn),
    ...(values.keyType === 'user_key' ? { user_id: userId } : {}),
    ...(values.keyType === 'user_key' && userTeam ? { team_id: userTeam.team_id } : {}),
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

/** The fields that differ from the key and that a save would act on. */
export function changedFields(values: EditValues, key: APIKeyResponse, costOpen: boolean): (keyof EditValues)[] {
  const before = valuesFromKey(key)
  return (Object.keys(values) as (keyof EditValues)[]).filter((f) => {
    // A cost edit made before the license lapsed is not sent, unless it removes the limit.
    if (!costOpen && (f === 'dailyCost' || f === 'monthlyCost') && values[f].trim() !== '') return false
    return values[f] !== before[f]
  })
}

/** Names of the fields that only org admins can change. */
export const LIMIT_LABELS: Record<keyof LimitValues, string> = {
  dailyTokens: 'Daily Token Limit',
  monthlyTokens: 'Monthly Token Limit',
  dailyCost: 'Daily Cost Limit',
  monthlyCost: 'Monthly Cost Limit',
  requestsPerMinute: 'Requests per Minute',
  tokensPerMinute: 'Tokens / minute',
  requestsPerDay: 'Requests per Day',
}

export function isLimitField(field: string): field is keyof LimitValues {
  return field in LIMIT_LABELS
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

/** expiresAt is the timestamp the save would send, so that both agree. */
export function validateEdit(
  values: EditValues,
  key: APIKeyResponse,
  orgAdmin: boolean,
  expiresAt: string | undefined,
): EditErrors {
  const errors: EditErrors = {}
  if (!values.name.trim()) errors.name = 'Name is required'
  if (!orgAdmin && extendsExpiry(expiresAt, key.expires_at)) {
    errors.expiresIn = 'Only an administrator can extend the expiry'
  }
  return errors
}

/** Only the fields that change; limit fields only for org admins. */
export function buildPatch(
  values: EditValues,
  key: APIKeyResponse,
  { orgAdmin, costOpen, expiresAt }: { orgAdmin: boolean; costOpen: boolean; expiresAt: string | undefined },
): Record<string, unknown> {
  const params: Record<string, unknown> = {}
  const name = values.name.trim()
  if (name !== key.name) params.name = name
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
