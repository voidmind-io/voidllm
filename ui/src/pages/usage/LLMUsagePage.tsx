import { useMemo, useState } from 'react'
import { CostIcon } from '../../components/ui/CostIcon'
import { StatCard } from '../../components/ui/StatCard'
import { Table } from '../../components/ui/Table'
import type { Column } from '../../components/ui/Table'
import { Button } from '../../components/ui/Button'
import { Select } from '../../components/ui/Select'
import { LoadError } from '../../components/features/privacy/LoadError'
import { AreaChart, DonutChart, HorizontalBar } from '../../components/ui/charts'
import { useMe } from '../../hooks/useMe'
import { useUsage, useMyUsage, useCrossOrgUsage } from '../../hooks/useUsage'
import type { UsageDataPoint } from '../../hooks/useUsage'
import { formatNumber, formatTokens, shortenId, formatCost } from '../../lib/utils'
import { exportData } from '../../lib/export'
import { isOrgAdmin } from '../../lib/roles'
import { cacheHitRate, formatHitRate } from '../../lib/cache'
import { buildTrendChartData, trendGroupBy } from '../../lib/timeSeries'
import { useChartColors } from '../../lib/chartColors'

const TIME_RANGES = ['24h', '7d', '30d', '90d'] as const
type TimeRange = (typeof TIME_RANGES)[number]

const BASE_GROUP_BY_OPTIONS = [
  { value: 'model', label: 'Model' },
  { value: 'team', label: 'Team' },
  { value: 'user', label: 'User' },
  { value: 'key', label: 'Key' },
  { value: 'day', label: 'Day' },
  { value: 'hour', label: 'Hour' },
]

const CROSS_ORG_GROUP_BY_OPTIONS = [
  ...BASE_GROUP_BY_OPTIONS,
  { value: 'org', label: 'Org' },
]

const GROUP_BY_HEADERS: Record<string, string> = {
  model: 'Model',
  team: 'Team',
  user: 'User',
  key: 'Key',
  day: 'Date',
  hour: 'Hour',
  org: 'Org',
}

function buildColumns(groupBy: string): Column<UsageDataPoint>[] {
  return [
    {
      key: 'group_key',
      header: GROUP_BY_HEADERS[groupBy] ?? 'Group',
      render: (row) =>
        row.group_label ? (
          <span className="flex items-center gap-2">
            <span className="text-text-primary">{row.group_label}</span>
            <span className="font-mono text-xs text-text-tertiary" title={row.group_key}>
              {shortenId(row.group_key)}
            </span>
          </span>
        ) : (
          <span className="font-mono text-text-primary">{row.group_key}</span>
        ),
    },
    {
      key: 'total_requests',
      header: 'Requests',
      align: 'right',
      render: (row) => (
        <span className="text-text-secondary">{formatNumber(row.total_requests)}</span>
      ),
    },
    {
      key: 'prompt_tokens',
      header: 'Prompt Tokens',
      align: 'right',
      render: (row) => (
        <span className="text-text-secondary">{formatTokens(row.prompt_tokens)}</span>
      ),
    },
    {
      key: 'cached_read_tokens',
      header: 'Cached Read Tokens',
      align: 'right',
      render: (row) => (
        <span className="text-text-secondary">{formatTokens(row.cached_read_tokens ?? 0)}</span>
      ),
    },
    {
      key: 'cache_write_tokens',
      header: 'Cache Write Tokens',
      align: 'right',
      render: (row) => (
        <span className="text-text-secondary">{formatTokens(row.cache_write_tokens ?? 0)}</span>
      ),
    },
    {
      key: 'completion_tokens',
      header: 'Completion Tokens',
      align: 'right',
      render: (row) => (
        <span className="text-text-secondary">{formatTokens(row.completion_tokens)}</span>
      ),
    },
    {
      key: 'total_tokens',
      header: 'Total Tokens',
      align: 'right',
      render: (row) => (
        <span className="text-text-primary font-medium">{formatTokens(row.total_tokens)}</span>
      ),
    },
    {
      key: 'cost_estimate',
      header: 'Cost',
      align: 'right',
      render: (row) => (
        <span className="text-text-secondary">{formatCost(row.cost_estimate)}</span>
      ),
    },
    {
      key: 'avg_duration_ms',
      header: 'Avg Duration',
      align: 'right',
      render: (row) => (
        <span className="text-text-tertiary">{formatNumber(Math.round(row.avg_duration_ms))} ms</span>
      ),
    },
  ]
}

const USAGE_EXPORT_HEADERS = [
  { key: 'group_key', label: 'Group' },
  { key: 'group_label', label: 'Name' },
  { key: 'total_requests', label: 'Requests' },
  { key: 'prompt_tokens', label: 'Prompt Tokens' },
  { key: 'cached_read_tokens', label: 'Cached Read Tokens' },
  { key: 'cache_write_tokens', label: 'Cache Write Tokens' },
  { key: 'completion_tokens', label: 'Completion Tokens' },
  { key: 'total_tokens', label: 'Total Tokens' },
  { key: 'cost_estimate', label: 'Cost' },
  { key: 'avg_duration_ms', label: 'Avg Duration (ms)' },
]

// ---------------------------------------------------------------------------
// Icons
// ---------------------------------------------------------------------------

function ActivityIcon() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      <polyline points="22 12 18 12 15 21 9 3 6 12 2 12" />
    </svg>
  )
}

function SparklesIcon() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      <path d="M12 3l1.88 5.76a1 1 0 00.95.69H21l-5.12 3.72a1 1 0 00-.36 1.12L17.4 20 12 16.28 6.6 20l1.88-5.71a1 1 0 00-.36-1.12L3 9.45h6.17a1 1 0 00.95-.69L12 3z" />
    </svg>
  )
}

function DownloadIcon() {
  return (
    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      <path d="M21 15v4a2 2 0 01-2 2H5a2 2 0 01-2-2v-4" />
      <polyline points="7 10 12 15 17 10" />
      <line x1="12" y1="15" x2="12" y2="3" />
    </svg>
  )
}

// ---------------------------------------------------------------------------
// LLMUsagePage
// ---------------------------------------------------------------------------

export default function LLMUsagePage() {
  const chartColors = useChartColors()
  const [range, setRange] = useState<TimeRange>('24h')
  const [groupBy, setGroupBy] = useState('model')
  const [crossOrg, setCrossOrg] = useState(false)

  const { data: me, isError: meFailed, refetch: refetchMe } = useMe()
  const orgId = me?.org_id ?? ''
  const isSystemAdmin = me?.is_system_admin === true
  const canViewOrgUsage = isOrgAdmin(me)
  const meLoaded = me !== undefined

  const crossOrgActive = crossOrg && isSystemAdmin

  const orgUsage = useUsage(orgId, range, groupBy, { enabled: canViewOrgUsage && !crossOrgActive })
  const myUsage = useMyUsage(range, groupBy, { enabled: meLoaded && !canViewOrgUsage && !crossOrgActive })
  const crossOrgUsage = useCrossOrgUsage({ range, groupBy }, crossOrgActive)

  const activeResult = crossOrgActive ? crossOrgUsage : canViewOrgUsage ? orgUsage : myUsage

  const usage = activeResult.data
  // Only a failed first request counts: data from an earlier one stays visible.
  const usageFailed = activeResult.isError && usage === undefined

  // Trend data - a separate query unless the table's answer already serves the chart
  // (same grouping, or hours that the chart can sum to days)
  const chartGroupBy = trendGroupBy(range)
  const needsTrend = !crossOrgActive && groupBy !== chartGroupBy && groupBy !== 'hour'
  const trendOrgUsage = useUsage(orgId, range, chartGroupBy, { enabled: canViewOrgUsage && needsTrend })
  const trendMyUsage = useMyUsage(range, chartGroupBy, { enabled: meLoaded && !canViewOrgUsage && needsTrend })
  const trendQuery = canViewOrgUsage ? trendOrgUsage : trendMyUsage
  const trendResponse = needsTrend ? trendQuery.data : usage
  const trendFailed = needsTrend && trendQuery.isError && trendQuery.data === undefined
  const trendData = useMemo(
    () =>
      buildTrendChartData(
        trendResponse,
        trendResponse?.data?.map((d) => ({ key: d.group_key, value: d.total_requests })),
        range,
      ),
    [trendResponse, range],
  )

  // When switching away from cross-org, reset group_by if it was set to 'org'
  const handleCrossOrgToggle = (next: boolean) => {
    if (next) {
      setGroupBy('org')
    } else if (groupBy === 'org') {
      setGroupBy('model')
    }
    setCrossOrg(next)
  }

  const groupByOptions = crossOrg && isSystemAdmin
    ? CROSS_ORG_GROUP_BY_OPTIONS
    : BASE_GROUP_BY_OPTIONS

  const totals = useMemo(() => {
    const empty = {
      requests: 0,
      tokens: 0,
      cost: 0,
      prompt: 0,
      completion: 0,
      cachedRead: 0,
      cacheWrite: 0,
    }
    if (!usage?.data) return empty
    return usage.data.reduce(
      (acc, d) => ({
        requests: acc.requests + d.total_requests,
        tokens: acc.tokens + d.total_tokens,
        cost: acc.cost + d.cost_estimate,
        prompt: acc.prompt + d.prompt_tokens,
        completion: acc.completion + d.completion_tokens,
        cachedRead: acc.cachedRead + (d.cached_read_tokens ?? 0),
        cacheWrite: acc.cacheWrite + (d.cache_write_tokens ?? 0),
      }),
      empty,
    )
  }, [usage])

  const sortedData = useMemo(() => {
    if (!usage?.data) return []
    return [...usage.data].sort((a, b) => b.total_tokens - a.total_tokens)
  }, [usage])

  const columns = useMemo(() => buildColumns(groupBy), [groupBy])

  const isDataLoading = !meLoaded || (usage === undefined && (crossOrgActive ? isSystemAdmin : canViewOrgUsage ? !!orgId : true))

  const totalPrompt = totals.prompt
  const totalCompletion = totals.completion
  const hitRate = cacheHitRate(totals.cachedRead, totals.prompt)

  const top5 = sortedData.slice(0, 5)

  if (!me && meFailed) {
    return <LoadError message="Failed to load your account." onRetry={() => void refetchMe()} />
  }

  return (
    <>
      {meLoaded && !canViewOrgUsage && (
        <div className="mb-6">
          <h2 className="text-base font-semibold text-text-primary">Your usage</h2>
          <p className="text-sm text-text-tertiary">Requests made with your own keys</p>
        </div>
      )}

      {/* Top controls: scope toggle + time range pills */}
      <div className="flex items-center gap-4 mb-6 flex-wrap">
        {isSystemAdmin && (
          <div className="inline-flex gap-1 p-1 rounded-lg bg-bg-tertiary">
            <button
              type="button"
              onClick={() => handleCrossOrgToggle(false)}
              className={
                !crossOrg
                  ? 'px-4 py-1.5 rounded-md text-sm font-medium bg-bg-secondary text-text-primary shadow-sm transition-colors'
                  : 'px-4 py-1.5 rounded-md text-sm font-medium text-text-tertiary hover:text-text-secondary transition-colors'
              }
            >
              My Organization
            </button>
            <button
              type="button"
              onClick={() => handleCrossOrgToggle(true)}
              className={
                crossOrg
                  ? 'px-4 py-1.5 rounded-md text-sm font-medium bg-bg-secondary text-text-primary shadow-sm transition-colors'
                  : 'px-4 py-1.5 rounded-md text-sm font-medium text-text-tertiary hover:text-text-secondary transition-colors'
              }
            >
              All Organizations
            </button>
          </div>
        )}

        <div className="inline-flex gap-1 p-1 rounded-lg bg-bg-tertiary">
          {TIME_RANGES.map((r) => (
            <button
              key={r}
              type="button"
              onClick={() => setRange(r)}
              className={
                range === r
                  ? 'px-3 py-1.5 rounded-md text-sm font-medium bg-bg-secondary text-text-primary shadow-sm transition-colors'
                  : 'px-3 py-1.5 rounded-md text-sm font-medium text-text-tertiary hover:text-text-secondary transition-colors'
              }
            >
              {r}
            </button>
          ))}
        </div>
      </div>

      {/* Stat cards */}
      {usageFailed ? (
        <div className="mb-6">
          <LoadError message="Failed to load the usage." onRetry={() => void activeResult.refetch()} />
        </div>
      ) : (
        <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-4 mb-6">
          <StatCard
            label="Total Requests"
            value={isDataLoading ? '...' : formatTokens(totals.requests)}
            icon={<ActivityIcon />}
            iconColor="purple"
          />
          <StatCard
            label="Total Tokens"
            value={isDataLoading ? '...' : formatTokens(totals.tokens)}
            icon={<SparklesIcon />}
            iconColor="blue"
          />
          <StatCard
            label="Est. Cost"
            value={isDataLoading ? '...' : formatCost(totals.cost)}
            icon={<CostIcon />}
            iconColor="green"
          />
          <StatCard
            label="Cache Hit Rate"
            value={isDataLoading ? '...' : formatHitRate(hitRate)}
            title={`cached reads / prompt tokens: ${formatNumber(totals.cachedRead)} / ${formatNumber(totals.prompt)}`}
            icon={<ActivityIcon />}
            iconColor="yellow"
          />
        </div>
      )}

      {/* Usage over Time chart - not shown in cross-org mode */}
      {!crossOrg && (needsTrend || !usageFailed) && (
        <div className="bg-bg-secondary rounded-xl border border-border p-6 mb-6">
          <h3 className="text-sm font-semibold text-text-primary mb-4">Usage over Time</h3>
          {trendFailed ? (
            <LoadError message="Failed to load the usage over time." onRetry={() => void trendQuery.refetch()} />
          ) : (
            <AreaChart
              data={trendData}
              height={220}
              formatValue={formatNumber}
            />
          )}
        </div>
      )}

      {/* Controls bar */}
      <div className="flex items-center gap-3 mb-6">
        <div className="ml-auto flex items-center gap-3 max-lg:flex-wrap max-lg:justify-end">
          {/* Inline Group by label + select */}
          <div className="flex items-center gap-2">
            <span className="text-xs text-text-tertiary whitespace-nowrap">Group by</span>
            <div className="w-36">
              <Select
                value={groupBy}
                onChange={setGroupBy}
                options={groupByOptions}
                fullWidth
              />
            </div>
          </div>

          {/* Export buttons */}
          <Button
            variant="secondary"
            size="sm"
            onClick={() =>
              exportData(
                sortedData as unknown as Record<string, unknown>[],
                USAGE_EXPORT_HEADERS,
                `voidllm-usage-${groupBy}`,
                'csv',
              )
            }
            disabled={sortedData.length === 0}
          >
            <span className="flex items-center gap-1.5">
              <DownloadIcon />
              CSV
            </span>
          </Button>
          <Button
            variant="secondary"
            size="sm"
            onClick={() =>
              exportData(
                sortedData as unknown as Record<string, unknown>[],
                USAGE_EXPORT_HEADERS,
                `voidllm-usage-${groupBy}`,
                'json',
              )
            }
            disabled={sortedData.length === 0}
          >
            <span className="flex items-center gap-1.5">
              <DownloadIcon />
              JSON
            </span>
          </Button>
        </div>
      </div>

      {!usageFailed && (
        <>
        {/* Main table */}
        <Table<UsageDataPoint>
          columns={columns}
          data={sortedData}
          keyExtractor={(row) => row.group_key}
          loading={isDataLoading}
          emptyMessage="No usage data for the selected time range"
        />

        {/* Bottom row - Top by Tokens + Token Distribution */}
        <div className="grid grid-cols-1 lg:grid-cols-2 gap-6 mt-6">
          <div className="bg-bg-secondary rounded-xl border border-border p-6">
            <h3 className="text-sm font-semibold text-text-primary mb-4">Top by Tokens</h3>
            <HorizontalBar
              items={top5.map((d) => ({
                id: d.group_key,
                label: d.group_label || d.group_key,
                value: d.total_tokens,
                detail: formatTokens(d.total_tokens),
              }))}
            />
          </div>

          <div className="bg-bg-secondary rounded-xl border border-border p-6">
            <h3 className="text-sm font-semibold text-text-primary mb-4">Token Distribution</h3>
            <DonutChart
              segments={[
                { label: 'Prompt', value: totalPrompt, color: chartColors.accent },
                { label: 'Completion', value: totalCompletion, color: chartColors.grid },
              ]}
              centerLabel="Total"
              centerValue={formatTokens(totalPrompt + totalCompletion)}
            />
          </div>
        </div>
        </>
      )}
    </>
  )
}
