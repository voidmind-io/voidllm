import { lazy, Suspense, useState, useMemo } from 'react'
import { PageHeader } from '../components/ui/PageHeader'
import { StatCard } from '../components/ui/StatCard'
import { Banner } from '../components/ui/Banner'
import { Dialog } from '../components/ui/Dialog'
import { Button } from '../components/ui/Button'
import { AreaChart } from '../components/ui/charts/AreaChart'
import { DonutChart } from '../components/ui/charts/DonutChart'
import { HorizontalBar } from '../components/ui/charts/HorizontalBar'
import { MiniTable } from '../components/ui/charts/MiniTable'
import type { MiniTableColumn } from '../components/ui/charts/MiniTable'
import { CostIcon } from '../components/ui/CostIcon'
import { LoadError } from '../components/features/privacy/LoadError'
import { useMe } from '../hooks/useMe'
import { useDashboardStats } from '../hooks/useDashboardStats'
import { useBudgetStatus } from '../hooks/useBudgetStatus'
import type { BudgetEntry, BudgetScope, BudgetStatus } from '../hooks/useBudgetStatus'
import { useTopModels } from '../hooks/useTopModels'
import type { UsageDataPoint } from '../hooks/useTopModels'
import { useUsage, useMyUsage } from '../hooks/useUsage'
import type { UsageRange } from '../lib/timeRange'
import { isOrgAdmin } from '../lib/roles'
import { buildTrendChartData, trendGroupBy } from '../lib/timeSeries'
import { useModelHealth } from '../hooks/useModelHealth'
import type { ModelHealthInfo } from '../hooks/useModelHealth'
import { useUpdateCheck } from '../hooks/useUpdateCheck'
import { formatTokens, formatNumber, formatMoney, formatIntegerString, formatCost } from '../lib/utils'
import { useChartColors } from '../lib/chartColors'

const Markdown = lazy(() =>
  import('../components/ui/Markdown').then((m) => ({ default: m.Markdown })),
)

// ---------------------------------------------------------------------------
// Time range helpers
// ---------------------------------------------------------------------------

type TimeRange = '24h' | '7d' | '30d'

/** Dashboard ranges use calendar arithmetic (setHours/setDate) when resolved. */
function toUsageRange(range: TimeRange): UsageRange {
  return `${range}-cal`
}

// ---------------------------------------------------------------------------
// Budget helpers
// ---------------------------------------------------------------------------

const SCOPE_LABELS: Record<BudgetScope, string> = {
  org: 'Organization',
  team: 'Team',
  user: 'User',
  key: 'Key',
}

function metricLabel(entry: BudgetEntry): string {
  return `${entry.window === 'daily' ? 'Daily' : 'Monthly'} ${entry.metric === 'cost' ? 'cost' : 'token'}`
}

function formatBudgetValue(entry: BudgetEntry, value: string): string {
  return entry.metric === 'cost' ? formatMoney(value) : formatIntegerString(value)
}

function formatResetsAt(iso: string): string {
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  const text = d.toLocaleString(undefined, { timeZone: 'UTC', dateStyle: 'medium', timeStyle: 'short' })
  return `${text} (UTC)`
}

// ---------------------------------------------------------------------------
// BudgetWarningBanners
// ---------------------------------------------------------------------------

export function BudgetWarningBanners({
  warnings,
  costEnforced = true,
}: {
  warnings: BudgetEntry[]
  costEnforced?: boolean
}) {
  if (warnings.length === 0) return null
  return (
    <div className="space-y-2">
      {warnings.map((w) => {
        const notEnforced = w.metric === 'cost' && !costEnforced
        return (
          <Banner
            key={`${w.scope}-${w.scope_id}-${w.metric}-${w.window}`}
            variant={notEnforced ? 'info' : w.percent > 90 ? 'error' : 'warning'}
            title={`${SCOPE_LABELS[w.scope]} ${w.name}: ${metricLabel(w)} budget at ${Math.round(w.percent)}% used${notEnforced ? ' (not enforced)' : ''}`}
          />
        )
      })}
    </div>
  )
}

// ---------------------------------------------------------------------------
// BudgetBar
// ---------------------------------------------------------------------------

function BudgetBar({
  entry,
  notEnforced,
}: {
  entry: BudgetEntry
  notEnforced: boolean
}) {
  const pct = Math.max(0, Math.min(entry.percent, 100))
  const color = pct > 90 ? 'bg-error' : pct > 70 ? 'bg-warning' : 'bg-accent'
  const resets = formatResetsAt(entry.resets_at)
  return (
    <div>
      <div className="flex justify-between gap-2 text-sm mb-1">
        <span className="text-text-secondary">
          {metricLabel(entry)} budget
          {notEnforced && <span className="ml-2 text-xs text-text-tertiary">not enforced</span>}
        </span>
        <span className="text-text-tertiary tabular-nums">
          {formatBudgetValue(entry, entry.used)} / {formatBudgetValue(entry, entry.limit)}
        </span>
      </div>
      <div
        className="h-2 bg-bg-tertiary rounded-full overflow-hidden"
        role="progressbar"
        aria-label={`${SCOPE_LABELS[entry.scope]} ${entry.name} ${metricLabel(entry)} budget`}
        aria-valuenow={Math.round(pct)}
        aria-valuemin={0}
        aria-valuemax={100}
      >
        <div className={`h-full rounded-full transition-all duration-300 ${color}`} style={{ width: `${pct}%` }} />
      </div>
      {resets !== '' && <p className="mt-1 text-xs text-text-tertiary">Resets {resets}</p>}
    </div>
  )
}

// ---------------------------------------------------------------------------
// BudgetSection
// ---------------------------------------------------------------------------

const WINDOW_ORDER: Record<string, number> = { daily: 0, monthly: 1 }
const METRIC_ORDER: Record<string, number> = { tokens: 0, cost: 1 }

export function BudgetSection({ status }: { status: BudgetStatus }) {
  const groups = new Map<string, { scope: BudgetScope; name: string; entries: BudgetEntry[] }>()
  for (const entry of status.budgets) {
    const key = `${entry.scope}:${entry.scope_id}`
    const group = groups.get(key) ?? { scope: entry.scope, name: entry.name, entries: [] }
    group.entries.push(entry)
    groups.set(key, group)
  }
  if (groups.size === 0) return null
  return (
    <div className="bg-bg-secondary rounded-xl border border-border p-6">
      <h2 className="text-lg font-semibold text-text-primary mb-6">Budgets</h2>
      <div className="space-y-6">
        {[...groups.entries()].map(([key, group]) => (
          <div key={key} className="space-y-4">
            <h3 className="text-sm font-medium text-text-primary">
              {group.name}
              <span className="ml-2 text-xs font-normal text-text-tertiary">{SCOPE_LABELS[group.scope]}</span>
            </h3>
            {[...group.entries]
              .sort(
                (x, y) =>
                  (METRIC_ORDER[x.metric] ?? 0) - (METRIC_ORDER[y.metric] ?? 0) ||
                  (WINDOW_ORDER[x.window] ?? 0) - (WINDOW_ORDER[y.window] ?? 0),
              )
              .map((entry) => (
                <BudgetBar
                  key={`${entry.metric}-${entry.window}`}
                  entry={entry}
                  notEnforced={entry.metric === 'cost' && !status.cost_enforced}
                />
              ))}
          </div>
        ))}
      </div>
    </div>
  )
}

// ---------------------------------------------------------------------------
// TimeRangePills
// ---------------------------------------------------------------------------

function TimeRangePills({
  value,
  onChange,
}: {
  value: TimeRange
  onChange: (r: TimeRange) => void
}) {
  const ranges: TimeRange[] = ['24h', '7d', '30d']
  return (
    <div className="flex items-center gap-1">
      {ranges.map((r) => (
        <button
          key={r}
          type="button"
          onClick={() => onChange(r)}
          className={
            value === r
              ? 'px-3 py-1 rounded-md text-xs font-medium bg-accent/20 text-accent border border-accent/30'
              : 'px-3 py-1 rounded-md text-xs font-medium text-text-tertiary hover:text-text-secondary hover:bg-bg-tertiary border border-transparent transition-colors'
          }
        >
          {r}
        </button>
      ))}
    </div>
  )
}

// ---------------------------------------------------------------------------
// Performance badge
// ---------------------------------------------------------------------------

function PerfBadge({ ms }: { ms: number }) {
  if (ms <= 0) return null
  if (ms < 100) {
    return (
      <span className="inline-flex items-center px-2 py-0.5 rounded-full text-[10px] font-medium bg-success/10 text-success">
        Fast
      </span>
    )
  }
  if (ms < 500) {
    return (
      <span className="inline-flex items-center px-2 py-0.5 rounded-full text-[10px] font-medium bg-warning/10 text-warning">
        Normal
      </span>
    )
  }
  return (
    <span className="inline-flex items-center px-2 py-0.5 rounded-full text-[10px] font-medium bg-error/10 text-error">
      Slow
    </span>
  )
}

// ---------------------------------------------------------------------------
// MiniTable column definitions — uses health check latency (server ping)
// instead of avg request duration which is misleading for streaming.
// ---------------------------------------------------------------------------

interface PerfRow {
  group_key: string
  health_latency_ms: number
  tps: number
}

function buildPerfRows(topModels: UsageDataPoint[], healthData: ModelHealthInfo[]): PerfRow[] {
  const healthMap = new Map(healthData.map((h) => [h.name, h]))
  return topModels.map((m) => {
    const h = healthMap.get(m.group_key)
    const tps = m.total_requests > 0 && m.avg_duration_ms > 0
      ? Math.round((m.total_tokens / m.total_requests) / (m.avg_duration_ms / 1000))
      : 0
    return {
      group_key: m.group_key,
      health_latency_ms: h?.latency_ms ?? 0,
      tps,
    }
  })
}

const performanceColumns: MiniTableColumn<PerfRow>[] = [
  {
    key: 'model',
    header: 'Model',
    render: (row) => (
      <span className="font-mono text-text-primary text-xs">{row.group_key}</span>
    ),
  },
  {
    key: 'latency',
    header: 'Latency',
    align: 'right',
    render: (row) => (
      <div className="flex items-center justify-end gap-2">
        <span className="text-text-secondary tabular-nums">
          {row.health_latency_ms > 0 ? `${row.health_latency_ms}ms` : '—'}
        </span>
        <PerfBadge ms={row.health_latency_ms} />
      </div>
    ),
  },
  {
    key: 'tps',
    header: 'Throughput',
    align: 'right',
    render: (row) => (
      <span className="text-text-secondary tabular-nums">
        {row.tps > 0 ? `${formatNumber(row.tps)} tok/s` : '—'}
      </span>
    ),
  },
]

// ---------------------------------------------------------------------------
// Icons (inline SVGs to avoid a dependency)
// ---------------------------------------------------------------------------

function IconActivity() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      <polyline points="22 12 18 12 15 21 9 3 6 12 2 12" />
    </svg>
  )
}

function IconZap() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      <polygon points="13 2 3 14 12 14 11 22 21 10 12 10 13 2" />
    </svg>
  )
}

function IconKey() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      <circle cx="7.5" cy="15.5" r="5.5" />
      <path d="M21 2l-9.6 9.6" />
      <path d="M15.5 7.5l3 3L22 7l-3-3" />
    </svg>
  )
}

function IconHeartPulse() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      <path d="M19 14c1.49-1.46 3-3.21 3-5.5A5.5 5.5 0 0 0 16.5 3c-1.76 0-3 .5-4.5 2-1.5-1.5-2.74-2-4.5-2A5.5 5.5 0 0 0 2 8.5c0 2.3 1.5 4.05 3 5.5l7 7Z" />
      <path d="M3.22 12H9.5l1.5-3 2 4.5 1.5-3h5.27" />
    </svg>
  )
}

function IconAlertTriangle() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      <path d="m21.73 18-8-14a2 2 0 0 0-3.48 0l-8 14A2 2 0 0 0 4 21h16a2 2 0 0 0 1.73-3Z" />
      <line x1="12" y1="9" x2="12" y2="13" />
      <line x1="12" y1="17" x2="12.01" y2="17" />
    </svg>
  )
}

function IconXCircle() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      <circle cx="12" cy="12" r="10" />
      <line x1="15" y1="9" x2="9" y2="15" />
      <line x1="9" y1="9" x2="15" y2="15" />
    </svg>
  )
}

function IconHelpCircle() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      <circle cx="12" cy="12" r="10" />
      <path d="M9.09 9a3 3 0 0 1 5.83 1c0 2-3 3-3 3" />
      <line x1="12" y1="17" x2="12.01" y2="17" />
    </svg>
  )
}

// ---------------------------------------------------------------------------
// DashboardPage
// ---------------------------------------------------------------------------

const scopeDescriptions: Record<string, string> = {
  org: 'Organization-wide usage overview',
  team: 'Your team usage overview',
  user: 'Your personal usage overview',
}

export default function DashboardPage() {
  const chartColors = useChartColors()
  const { data: me, isError: meFailed, refetch: refetchMe } = useMe()
  const statsQuery = useDashboardStats()
  const stats = statsQuery.data
  // Only a failed first request counts: data from an earlier one stays visible.
  const statsFailed = statsQuery.isError && stats === undefined
  const statsLoading = stats === undefined
  const { data: updateInfo } = useUpdateCheck()
  const [timeRange, setTimeRange] = useState<TimeRange>('7d')
  const [showUpdateDialog, setShowUpdateDialog] = useState(false)

  const availableVersion = updateInfo?.available_version
  const [manualDismiss, setManualDismiss] = useState(false)

  const updateDismissed = manualDismiss || !availableVersion ||
    localStorage.getItem(`update_dismissed_${availableVersion}`) === 'true'

  function dismissUpdate() {
    if (updateInfo?.available_version) {
      localStorage.setItem(`update_dismissed_${updateInfo.available_version}`, 'true')
    }
    setManualDismiss(true)
    setShowUpdateDialog(false)
  }

  const { data: budgetStatus, isError: budgetError } = useBudgetStatus()
  const canViewOrgUsage = isOrgAdmin(me)
  const orgId = me?.org_id ?? ''

  const topModelsQuery = useTopModels(orgId, canViewOrgUsage)
  const { data: topModels, isLoading: modelsLoading } = topModelsQuery
  const topModelsFailed = topModelsQuery.isError && topModels === undefined
  const { data: modelHealth } = useModelHealth()

  // Performance rows combining usage data with health check latency
  const perfRows = useMemo(
    () => buildPerfRows(topModels?.data ?? [], modelHealth?.models ?? []),
    [topModels?.data, modelHealth?.models],
  )

  // Time-series data for the area chart
  const usageRange = toUsageRange(timeRange)

  const seriesGroupBy = trendGroupBy(usageRange)
  const orgSeries = useUsage(orgId, usageRange, seriesGroupBy, { enabled: canViewOrgUsage })
  const mySeries = useMyUsage(usageRange, seriesGroupBy, {
    enabled: me !== undefined && !canViewOrgUsage,
  })
  const seriesQuery = canViewOrgUsage ? orgSeries : mySeries
  const { data: usageSeries, isLoading: seriesLoading } = seriesQuery
  const seriesFailed = seriesQuery.isError && usageSeries === undefined

  // Team usage (admin only), always a true last-24h window
  const teamUsageQuery = useUsage(orgId, '24h-cal', 'team', { enabled: canViewOrgUsage })
  const { data: teamUsage, isLoading: teamUsageLoading } = teamUsageQuery
  const teamUsageFailed = teamUsageQuery.isError && teamUsage === undefined

  const scope = stats?.scope ?? 'user'
  const description = scopeDescriptions[scope] ?? 'Your VoidLLM usage overview'
  const isOrgScope = scope === 'org'

  // Build area chart data from usage series
  const areaData = useMemo(() => {
    // No requests at all shows the "No data" message instead of a flat line.
    if (!usageSeries?.data?.length) return []
    return buildTrendChartData(
      usageSeries,
      usageSeries.data.map((d) => ({ key: d.group_key, value: d.total_requests })),
      usageRange,
      (day) => day,
    )
  }, [usageSeries, usageRange])

  // Build horizontal bar data for top models
  const topModelsBars = useMemo(() => {
    if (!topModels?.data) return []
    return topModels.data.slice(0, 6).map((m) => ({
      id: m.group_key,
      label: m.group_label || m.group_key,
      value: m.total_tokens,
      detail: `${formatTokens(m.total_tokens)} Tokens`,
    }))
  }, [topModels])

  // Build donut segments from prompt/completion token split
  const donutSegments = useMemo(() => {
    if (!topModels?.data || topModels.data.length === 0) return []
    const totalPrompt = topModels.data.reduce((acc, m) => acc + m.prompt_tokens, 0)
    const totalCompletion = topModels.data.reduce((acc, m) => acc + m.completion_tokens, 0)
    if (totalPrompt + totalCompletion === 0) return []
    return [
      { label: 'Prompt', value: totalPrompt, color: chartColors.accent },
      { label: 'Completion', value: totalCompletion, color: chartColors.grid },
    ]
  }, [topModels, chartColors])

  // Build team usage bars (admin only)
  const teamBars = useMemo(() => {
    if (!teamUsage?.data) return []
    return teamUsage.data.slice(0, 6).map((t) => ({
      id: t.group_key,
      label: t.group_label || t.group_key,
      value: t.total_requests,
      detail: `${formatNumber(t.total_requests)} Req`,
    }))
  }, [teamUsage])

  const skeletonValue = '...'

  return (
    <>
      <PageHeader title="Dashboard" description={description} />

      <div className="space-y-6">
        {/* Budget warnings */}
        {(budgetStatus?.warnings?.length ?? 0) > 0 && (
          <BudgetWarningBanners
            warnings={budgetStatus?.warnings ?? []}
            costEnforced={budgetStatus?.cost_enforced ?? true}
          />
        )}
        {budgetError && budgetStatus == null && (
          <p className="text-xs text-text-tertiary">Budget status unavailable</p>
        )}

        {/* Update notification */}
        {updateInfo?.needs_update && !updateDismissed && (
          <div onClick={() => setShowUpdateDialog(true)} className="cursor-pointer">
            <Banner
              variant="info"
              title={`VoidLLM ${updateInfo.available_version} is available (current: ${updateInfo.current_version})`}
              onDismiss={(e) => {
                e.stopPropagation()
                dismissUpdate()
              }}
            />
          </div>
        )}

        {!me && meFailed && (
          <LoadError message="Failed to load your account." onRetry={() => void refetchMe()} />
        )}

        {/* Stat cards */}
        {statsFailed ? (
          <LoadError message="Failed to load the dashboard statistics." onRetry={() => void statsQuery.refetch()} />
        ) : (
          <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-4 gap-5">
            <StatCard
              label="Requests (24h)"
              value={statsLoading ? skeletonValue : formatNumber(stats?.requests_24h ?? 0)}
              icon={<IconActivity />}
              iconColor="purple"
            />
            <StatCard
              label="Tokens (24h)"
              value={statsLoading ? skeletonValue : formatTokens(stats?.tokens_24h ?? 0)}
              icon={<IconZap />}
              iconColor="blue"
            />
            <StatCard
              label="Est. Cost (24h)"
              value={statsLoading ? skeletonValue : formatCost(stats?.cost_estimate_24h ?? 0)}
              icon={<CostIcon width="16" height="16" />}
              iconColor="green"
            />
            <StatCard
              label="Active Keys"
              value={statsLoading ? skeletonValue : formatNumber(stats?.active_keys ?? 0)}
              icon={<IconKey />}
              iconColor="pink"
            />
          </div>
        )}

        {/* Model Health summary — only shown when at least one model has health data */}
        {!statsLoading &&
          (stats?.models_healthy ?? 0) + (stats?.models_degraded ?? 0) + (stats?.models_unhealthy ?? 0) +
            (stats?.models_unknown ?? 0) > 0 && (
            <div>
              <h2 className="text-sm font-medium text-text-tertiary uppercase tracking-wider mb-3">
                Model Health
              </h2>
              <div className="grid grid-cols-1 sm:grid-cols-4 gap-4">
                <StatCard
                  label="Healthy"
                  value={stats?.models_healthy ?? 0}
                  icon={<IconHeartPulse />}
                  iconColor="green"
                />
                <StatCard
                  label="Degraded"
                  value={stats?.models_degraded ?? 0}
                  icon={<IconAlertTriangle />}
                  iconColor="yellow"
                />
                <StatCard
                  label="Unhealthy"
                  value={stats?.models_unhealthy ?? 0}
                  icon={<IconXCircle />}
                  iconColor="red"
                />
                <StatCard
                  label="Unknown"
                  value={stats?.models_unknown ?? 0}
                  icon={<IconHelpCircle />}
                  iconColor="blue"
                />
              </div>
            </div>
          )}

        {/* Budget section */}
        {budgetStatus != null && <BudgetSection status={budgetStatus} />}

        {/* Requests over time */}
        {orgId !== '' && (
          <div className="bg-bg-secondary rounded-xl border border-border p-6">
            <div className="flex items-center justify-between mb-6">
              <h2 className="text-lg font-semibold text-text-primary">Requests over Time</h2>
              <TimeRangePills value={timeRange} onChange={setTimeRange} />
            </div>
            {seriesFailed ? (
              <LoadError message="Failed to load the requests." onRetry={() => void seriesQuery.refetch()} />
            ) : seriesLoading ? (
              <div
                className="rounded-lg bg-bg-tertiary animate-pulse"
                style={{ height: 220 }}
                aria-label="Loading chart"
              />
            ) : areaData.length > 0 ? (
              <AreaChart
                data={areaData}
                height={220}
                color="accent"
                formatValue={formatNumber}
              />
            ) : (
              <div
                className="flex items-center justify-center text-text-tertiary text-sm"
                style={{ height: 220 }}
              >
                No data for this period
              </div>
            )}
          </div>
        )}

        {/* Top models + token distribution (admin only) */}
        {canViewOrgUsage && (
          <div className="grid grid-cols-1 lg:grid-cols-2 gap-6">
            {/* Top Models */}
            <div className="bg-bg-secondary rounded-xl border border-border p-6">
              <h2 className="text-lg font-semibold text-text-primary mb-6">Top Models</h2>
              {topModelsFailed ? (
                <LoadError message="Failed to load the top models." onRetry={() => void topModelsQuery.refetch()} />
              ) : modelsLoading ? (
                <div className="space-y-5">
                  {[1, 2, 3].map((i) => (
                    <div key={i} className="space-y-1.5">
                      <div className="h-3 w-32 bg-bg-tertiary rounded animate-pulse" />
                      <div className="h-2.5 bg-bg-tertiary rounded-full animate-pulse" />
                    </div>
                  ))}
                </div>
              ) : topModelsBars.length > 0 ? (
                <HorizontalBar items={topModelsBars} />
              ) : (
                <p className="text-sm text-text-tertiary">No model usage in the last 24 hours</p>
              )}
            </div>

            {/* Token Distribution */}
            <div className="bg-bg-secondary rounded-xl border border-border p-6">
              <h2 className="text-lg font-semibold text-text-primary mb-6">Token Distribution</h2>
              {topModelsFailed ? (
                <LoadError message="Failed to load the token distribution." onRetry={() => void topModelsQuery.refetch()} />
              ) : modelsLoading ? (
                <div className="flex justify-center">
                  <div className="w-48 h-48 rounded-full bg-bg-tertiary animate-pulse" />
                </div>
              ) : donutSegments.length > 0 ? (
                <div className="flex justify-center">
                  <DonutChart
                    segments={donutSegments}
                    centerLabel="Total tokens"
                    centerValue={formatTokens(
                      donutSegments.reduce((acc, s) => acc + s.value, 0),
                    )}
                    size={192}
                    strokeWidth={20}
                  />
                </div>
              ) : (
                <p className="text-sm text-text-tertiary">No token data available</p>
              )}
            </div>
          </div>
        )}

        {/* Team usage + model performance (admin only) */}
        {canViewOrgUsage && isOrgScope && (
          <div className="grid grid-cols-1 lg:grid-cols-2 gap-6">
            {/* Usage by Team */}
            <div className="bg-bg-secondary rounded-xl border border-border p-6">
              <h2 className="text-lg font-semibold text-text-primary mb-6">Usage by Team</h2>
              {teamUsageFailed ? (
                <LoadError message="Failed to load the usage by team." onRetry={() => void teamUsageQuery.refetch()} />
              ) : teamUsageLoading ? (
                <div className="space-y-5">
                  {[1, 2, 3].map((i) => (
                    <div key={i} className="space-y-1.5">
                      <div className="h-3 w-24 bg-bg-tertiary rounded animate-pulse" />
                      <div className="h-2.5 bg-bg-tertiary rounded-full animate-pulse" />
                    </div>
                  ))}
                </div>
              ) : teamBars.length > 0 ? (
                <HorizontalBar items={teamBars} color="info" />
              ) : (
                <p className="text-sm text-text-tertiary">No team usage in the last 24 hours</p>
              )}
            </div>

            {/* Model Performance */}
            <div className="bg-bg-secondary rounded-xl border border-border p-6">
              <h2 className="text-lg font-semibold text-text-primary mb-6">Model Performance</h2>
              {topModelsFailed ? (
                <LoadError message="Failed to load the model performance." onRetry={() => void topModelsQuery.refetch()} />
              ) : modelsLoading ? (
                <div className="space-y-3">
                  {[1, 2, 3].map((i) => (
                    <div key={i} className="h-8 bg-bg-tertiary rounded animate-pulse" />
                  ))}
                </div>
              ) : perfRows.length > 0 ? (
                <MiniTable<PerfRow>
                  columns={performanceColumns}
                  data={perfRows}
                />
              ) : (
                <p className="text-sm text-text-tertiary">No model data available</p>
              )}
            </div>
          </div>
        )}
      </div>

      {/* Update detail dialog */}
      {updateInfo != null && (
        <Dialog
          open={showUpdateDialog}
          onClose={() => setShowUpdateDialog(false)}
          title={`VoidLLM ${updateInfo.available_version ?? ''}`}
          footer={
            <div className="flex gap-3">
              {updateInfo.release_url != null && (
                <a
                  href={updateInfo.release_url}
                  target="_blank"
                  rel="noopener noreferrer"
                  /* text-white on the accent brand fill: WCAG AA in both themes; allow-listed */
                  className="inline-flex items-center gap-2 text-sm font-bold bg-accent hover:bg-accent/90 text-white px-4 py-2 rounded-lg transition-all duration-200"
                >
                  View on GitHub
                  <svg className="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                    <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M10 6H6a2 2 0 00-2 2v10a2 2 0 002 2h10a2 2 0 002-2v-4M14 4h6m0 0v6m0-6L10 14" />
                  </svg>
                </a>
              )}
              <Button
                variant="secondary"
                onClick={dismissUpdate}
              >
                Dismiss
              </Button>
            </div>
          }
        >
          <p className="text-xs text-text-tertiary mb-4">
            You are running {updateInfo.current_version}
          </p>
          {updateInfo.release_notes != null && (
            <div className="text-sm text-text-secondary">
              <Suspense fallback={<p className="text-sm text-text-tertiary">Loading release notes...</p>}>
                <Markdown>{updateInfo.release_notes}</Markdown>
              </Suspense>
            </div>
          )}
        </Dialog>
      )}
    </>
  )
}
