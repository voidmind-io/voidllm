import React, { useState } from 'react'
import { ApiError } from '../api/client'
import { Input } from '../components/ui/Input'
import { Button } from '../components/ui/Button'
import { UnsavedChangesGuard } from '../components/features/UnsavedChangesGuard'
import { useMe } from '../hooks/useMe'
import { useOrg, useUpdateOrg } from '../hooks/useOrg'
import type { OrgResponse, UpdateOrgParams } from '../hooks/useOrg'
import { useToast } from '../hooks/useToast'
import { useUnsavedChanges } from '../hooks/useUnsavedChanges'
import { isOrgAdmin } from '../lib/roles'
import { useCostLimitsAvailable } from '../hooks/useCostLimitsAvailable'
import { PersonalMCPServersAdmin } from '../components/features/PersonalMCPServersAdmin'
import { PersonalMCPServersToggle } from '../components/features/PersonalMCPServersToggle'
import { CostLimitFields } from '../components/features/CostLimitFields'
import { parseLimitInput, effectiveMoneyInput, costLimitToInput, decimalEquals } from '../lib/utils'

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

interface FormState {
  name: string
  slug: string
  dailyTokenLimit: string
  monthlyTokenLimit: string
  dailyCostLimit: string
  monthlyCostLimit: string
  requestsPerMinute: string
  tokensPerMinute: string
  requestsPerDay: string
}

function formFromOrg(org: OrgResponse): FormState {
  return {
    name: org.name,
    slug: org.slug,
    dailyTokenLimit: String(org.daily_token_limit),
    monthlyTokenLimit: String(org.monthly_token_limit),
    dailyCostLimit: costLimitToInput(org.daily_cost_limit),
    monthlyCostLimit: costLimitToInput(org.monthly_cost_limit),
    requestsPerMinute: String(org.requests_per_minute),
    tokensPerMinute: String(org.tokens_per_minute),
    requestsPerDay: String(org.requests_per_day),
  }
}

// ---------------------------------------------------------------------------
// OrgSettingsForm — mounted only once org data is available.
// Receives org as a prop so initial state can be set without useEffect.
// ---------------------------------------------------------------------------

interface OrgSettingsFormProps {
  org: OrgResponse
  readOnly: boolean
}

function OrgSettingsForm({ org, readOnly }: OrgSettingsFormProps) {
  const updateOrg = useUpdateOrg(org.id, { networkMode: 'always' })
  const { toast } = useToast()

  const [form, setForm] = useState<FormState>(() => formFromOrg(org))
  // Snapshot of the values the user saw; changes are computed against it so a
  // background refetch cannot cause untouched fields to overwrite newer values.
  const [base, setBase] = useState<OrgResponse>(org)
  const [nameError, setNameError] = useState<string | undefined>()
  const [slugError, setSlugError] = useState<string | undefined>()

  const dailyTokenLimit = parseLimitInput(form.dailyTokenLimit)
  const monthlyTokenLimit = parseLimitInput(form.monthlyTokenLimit)
  const costOpen = useCostLimitsAvailable()
  const dailyCostLimit = effectiveMoneyInput(form.dailyCostLimit, costOpen, base.daily_cost_limit)
  const monthlyCostLimit = effectiveMoneyInput(form.monthlyCostLimit, costOpen, base.monthly_cost_limit)
  const requestsPerMinute = parseLimitInput(form.requestsPerMinute)
  const tokensPerMinute = parseLimitInput(form.tokensPerMinute)
  const requestsPerDay = parseLimitInput(form.requestsPerDay)

  const hasLimitError = Boolean(
    dailyTokenLimit.error ||
      monthlyTokenLimit.error ||
      dailyCostLimit.error ||
      monthlyCostLimit.error ||
      requestsPerMinute.error ||
      tokensPerMinute.error ||
      requestsPerDay.error,
  )

  const isDirty =
    form.name !== base.name ||
    form.slug !== base.slug ||
    dailyTokenLimit.value !== base.daily_token_limit ||
    monthlyTokenLimit.value !== base.monthly_token_limit ||
    !decimalEquals(dailyCostLimit.value, base.daily_cost_limit) ||
    !decimalEquals(monthlyCostLimit.value, base.monthly_cost_limit) ||
    requestsPerMinute.value !== base.requests_per_minute ||
    tokensPerMinute.value !== base.tokens_per_minute ||
    requestsPerDay.value !== base.requests_per_day

  const guard = useUnsavedChanges(isDirty || hasLimitError, updateOrg.isPending)

  function patch(field: keyof FormState) {
    return (e: React.ChangeEvent<HTMLInputElement>) =>
      setForm((prev) => ({ ...prev, [field]: e.target.value }))
  }

  function validate(): boolean {
    let valid = true

    if (!form.name.trim()) {
      setNameError('Name is required')
      valid = false
    } else {
      setNameError(undefined)
    }

    if (!form.slug.trim()) {
      setSlugError('Slug is required')
      valid = false
    } else {
      setSlugError(undefined)
    }

    return valid
  }

  function handleSubmit(e: React.FormEvent) {
    e.preventDefault()
    if (!validate() || hasLimitError) return

    const params: UpdateOrgParams = {}
    const name = form.name.trim()
    const slug = form.slug.trim()
    if (name !== base.name) params.name = name
    if (slug !== base.slug) params.slug = slug
    if (dailyTokenLimit.value !== base.daily_token_limit) params.daily_token_limit = dailyTokenLimit.value
    if (monthlyTokenLimit.value !== base.monthly_token_limit) params.monthly_token_limit = monthlyTokenLimit.value
    if (!decimalEquals(dailyCostLimit.value, base.daily_cost_limit)) params.daily_cost_limit = dailyCostLimit.value
    if (!decimalEquals(monthlyCostLimit.value, base.monthly_cost_limit)) params.monthly_cost_limit = monthlyCostLimit.value
    if (requestsPerMinute.value !== base.requests_per_minute) params.requests_per_minute = requestsPerMinute.value
    if (tokensPerMinute.value !== base.tokens_per_minute) params.tokens_per_minute = tokensPerMinute.value
    if (requestsPerDay.value !== base.requests_per_day) params.requests_per_day = requestsPerDay.value

    updateOrg.mutate(params, {
      onSuccess: (updated) => {
        guard.saved()
        setBase(updated)
        setForm(formFromOrg(updated))
        toast({ variant: 'success', message: 'Settings saved' })
      },
      onError: (err) => {
        toast({
          variant: 'error',
          message: err instanceof Error ? err.message : 'Failed to save settings',
        })
      },
    })
  }

  return (
    <form onSubmit={handleSubmit} noValidate className="p-6 space-y-6">
      <div className="space-y-4">
        <Input
          label="Name"
          value={form.name}
          onChange={patch('name')}
          placeholder="e.g. VoidMind GmbH"
          error={nameError}
          disabled={readOnly || updateOrg.isPending}
        />
        <Input
          label="Slug"
          value={form.slug}
          onChange={patch('slug')}
          placeholder="e.g. voidmind"
          description="Used in URLs and API references. Lowercase letters, numbers, and hyphens only."
          error={slugError}
          disabled={readOnly || updateOrg.isPending}
          className="font-mono"
        />
      </div>

      <div>
        <div className="flex items-center gap-3 mb-4">
          <div className="h-px flex-1 bg-border" />
          <span className="text-xs font-medium text-text-tertiary uppercase tracking-wider">
            Limits
          </span>
          <div className="h-px flex-1 bg-border" />
        </div>

        <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
          <Input
            label="Daily Token Limit"
            type="text"
            inputMode="numeric"
            value={form.dailyTokenLimit}
            onChange={patch('dailyTokenLimit')}
            description="0 = unlimited"
            error={dailyTokenLimit.error}
            disabled={readOnly || updateOrg.isPending}
          />
          <Input
            label="Monthly Token Limit"
            type="text"
            inputMode="numeric"
            value={form.monthlyTokenLimit}
            onChange={patch('monthlyTokenLimit')}
            description="0 = unlimited"
            error={monthlyTokenLimit.error}
            disabled={readOnly || updateOrg.isPending}
          />
          <CostLimitFields
            dailyValue={form.dailyCostLimit}
            monthlyValue={form.monthlyCostLimit}
            onDailyChange={(v) => setForm((prev) => ({ ...prev, dailyCostLimit: v }))}
            onMonthlyChange={(v) => setForm((prev) => ({ ...prev, monthlyCostLimit: v }))}
            disabled={readOnly || updateOrg.isPending}
            storedDaily={base.daily_cost_limit}
            storedMonthly={base.monthly_cost_limit}
          />
          <Input
            label="Requests / Minute"
            type="text"
            inputMode="numeric"
            value={form.requestsPerMinute}
            onChange={patch('requestsPerMinute')}
            description="0 = unlimited"
            error={requestsPerMinute.error}
            disabled={readOnly || updateOrg.isPending}
          />
          <Input
            label="Tokens / minute"
            type="text"
            inputMode="numeric"
            value={form.tokensPerMinute}
            onChange={patch('tokensPerMinute')}
            description="Burst limit on tokens per minute (prompt-cache reads are not counted). 0 = unlimited."
            error={tokensPerMinute.error}
            disabled={readOnly || updateOrg.isPending}
          />
          <Input
            label="Requests / Day"
            type="text"
            inputMode="numeric"
            value={form.requestsPerDay}
            onChange={patch('requestsPerDay')}
            description="0 = unlimited"
            error={requestsPerDay.error}
            disabled={readOnly || updateOrg.isPending}
          />
        </div>
      </div>

      {readOnly ? (
        <p className="text-sm text-text-tertiary">
          Contact your org admin to change settings.
        </p>
      ) : (
        <div className="flex justify-end">
          <Button
            type="submit"
            loading={updateOrg.isPending}
            disabled={!isDirty || hasLimitError}
          >
            Save Changes
          </Button>
        </div>
      )}

      <UnsavedChangesGuard guard={guard} />
    </form>
  )
}

// ---------------------------------------------------------------------------
// OrgSettingsCard — handles loading state, then delegates to OrgSettingsForm.
// The `key={org.id}` ensures the form re-initialises if the org ever changes.
// ---------------------------------------------------------------------------

interface OrgSettingsCardProps {
  orgId: string
  isAdmin: boolean
}

function OrgSettingsCard({ orgId, isAdmin }: OrgSettingsCardProps) {
  const { data: org, isLoading, error } = useOrg(orgId, { enabled: isAdmin })

  return (
    <div className="rounded-lg border border-border bg-bg-secondary">
      <div className="px-6 py-4 border-b border-border">
        <h2 className="text-sm font-semibold text-text-primary">Organization</h2>
      </div>

      {!isAdmin ? (
        <div className="p-6">
          <p className="text-sm text-text-tertiary">
            Only organization admins can view organization settings.
          </p>
        </div>
      ) : error ? (
        <div className="p-6">
          <p className="text-sm text-text-tertiary">
            {error instanceof ApiError && error.status === 403
              ? 'Only organization admins can view organization settings.'
              : 'Failed to load organization settings.'}
          </p>
        </div>
      ) : isLoading || !org ? (
        <div className="p-6 space-y-4">
          <div className="h-4 w-32 rounded bg-bg-tertiary animate-pulse" />
          <div className="h-9 w-full rounded bg-bg-tertiary animate-pulse" />
          <div className="h-9 w-full rounded bg-bg-tertiary animate-pulse" />
          <div className="h-px bg-border" />
          <div className="h-4 w-24 rounded bg-bg-tertiary animate-pulse" />
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
            <div className="h-9 rounded bg-bg-tertiary animate-pulse" />
            <div className="h-9 rounded bg-bg-tertiary animate-pulse" />
            <div className="h-9 rounded bg-bg-tertiary animate-pulse" />
            <div className="h-9 rounded bg-bg-tertiary animate-pulse" />
          </div>
        </div>
      ) : (
        <OrgSettingsForm key={org.id} org={org} readOnly={false} />
      )}
    </div>
  )
}

function PersonalMCPServersSetting({ orgId }: { orgId: string }) {
  const { data: org } = useOrg(orgId)
  if (!org) return null
  return <PersonalMCPServersToggle org={org} />
}

// ---------------------------------------------------------------------------
// SettingsPage
// ---------------------------------------------------------------------------

export default function SettingsPage() {
  const { data: me } = useMe()
  const orgId = me?.org_id ?? ''
  const isAdmin = isOrgAdmin(me)

  return (
    <div className="max-w-2xl space-y-6">
      {orgId && <OrgSettingsCard orgId={orgId} isAdmin={isAdmin} />}
      {orgId && isAdmin && <PersonalMCPServersSetting orgId={orgId} />}
      {orgId && isAdmin && <PersonalMCPServersAdmin orgId={orgId} />}
    </div>
  )
}
