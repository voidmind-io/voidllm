import { useMemo } from 'react'
import { Link } from 'react-router-dom'
import { CostIcon } from '../../components/ui/CostIcon'
import { StatCard } from '../../components/ui/StatCard'
import { AreaChart } from '../../components/ui/charts'
import { LoadError } from '../../components/features/privacy/LoadError'
import { useMe } from '../../hooks/useMe'
import { useUsage, useMyUsage } from '../../hooks/useUsage'
import { useMCPUsage } from '../../hooks/useMCPUsage'
import { isOrgAdmin } from '../../lib/roles'
import { formatNumber, formatTokens, formatCost } from '../../lib/utils'
import { buildTrendChartData } from '../../lib/timeSeries'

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

function ToolIcon() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      <path d="M14.7 6.3a1 1 0 000 1.4l1.6 1.6a1 1 0 001.4 0l3.77-3.77a6 6 0 01-7.94 7.94l-6.91 6.91a2.12 2.12 0 01-3-3l6.91-6.91a6 6 0 017.94-7.94l-3.76 3.76z" />
    </svg>
  )
}

function CheckCircleIcon() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      <path d="M22 11.08V12a10 10 0 11-5.93-9.14" />
      <polyline points="22 4 12 14.01 9 11.01" />
    </svg>
  )
}

function ClockIcon() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      <circle cx="12" cy="12" r="10" />
      <polyline points="12 6 12 12 16 14" />
    </svg>
  )
}

function ArrowRightIcon() {
  return (
    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      <line x1="5" y1="12" x2="19" y2="12" />
      <polyline points="12 5 19 12 12 19" />
    </svg>
  )
}

// ---------------------------------------------------------------------------
// UsageOverviewPage
// ---------------------------------------------------------------------------

export default function UsageOverviewPage() {
  const { data: me, isError: meFailed, refetch: refetchMe } = useMe()
  const orgId = me?.org_id ?? ''

  const canViewOrgUsage = isOrgAdmin(me)
  const meLoaded = me !== undefined

  // LLM: 24h totals + 7d daily trend (org-wide for admins, own usage otherwise)
  const orgLlmTotals = useUsage(orgId, '24h', 'model', { enabled: canViewOrgUsage })
  const orgLlmTrend = useUsage(orgId, '7d', 'day', { enabled: canViewOrgUsage })
  const myLlmTotals = useMyUsage('24h', 'model', { enabled: meLoaded && !canViewOrgUsage })
  const myLlmTrend = useMyUsage('7d', 'day', { enabled: meLoaded && !canViewOrgUsage })
  const llmTotals = canViewOrgUsage ? orgLlmTotals : myLlmTotals
  const llmTrend = canViewOrgUsage ? orgLlmTrend : myLlmTrend

  // MCP: 24h totals + 7d daily trend (org admins only)
  const mcpTotals = useMCPUsage(orgId, '24h', 'server', { enabled: canViewOrgUsage })
  const mcpTrend = useMCPUsage(orgId, '7d', 'day', { enabled: canViewOrgUsage })

  const llmTrendData = useMemo(
    () =>
      buildTrendChartData(
        llmTrend.data,
        llmTrend.data?.data?.map((d) => ({ key: d.group_key, value: d.total_requests })),
        '7d',
      ),
    [llmTrend.data],
  )
  const mcpTrendData = useMemo(
    () =>
      buildTrendChartData(
        mcpTrend.data,
        mcpTrend.data?.data?.map((d) => ({ key: d.group_key, value: d.total_calls })),
        '7d',
      ),
    [mcpTrend.data],
  )

  const llmSummary = useMemo(() => {
    if (!llmTotals.data?.data) return { requests: 0, tokens: 0, cost: 0 }
    return llmTotals.data.data.reduce(
      (acc, d) => ({
        requests: acc.requests + d.total_requests,
        tokens: acc.tokens + d.total_tokens,
        cost: acc.cost + d.cost_estimate,
      }),
      { requests: 0, tokens: 0, cost: 0 },
    )
  }, [llmTotals.data])

  const mcpSummary = useMemo(() => {
    if (!mcpTotals.data?.data) return { calls: 0, success: 0, totalDurationMs: 0 }
    return mcpTotals.data.data.reduce(
      (acc, d) => ({
        calls: acc.calls + d.total_calls,
        success: acc.success + d.success_count,
        totalDurationMs: acc.totalDurationMs + d.avg_duration_ms * d.total_calls,
      }),
      { calls: 0, success: 0, totalDurationMs: 0 },
    )
  }, [mcpTotals.data])

  const mcpSuccessRate = mcpSummary.calls > 0 ? (mcpSummary.success / mcpSummary.calls) * 100 : 0
  const mcpAvgDuration = mcpSummary.calls > 0 ? mcpSummary.totalDurationMs / mcpSummary.calls : 0

  const llmLoading = !meLoaded || (llmTotals.data === undefined && (canViewOrgUsage ? !!orgId : true))
  const mcpLoading = mcpTotals.data === undefined && !!orgId
  // Only a failed first request counts: data from an earlier one stays visible.
  const llmTotalsFailed = llmTotals.isError && llmTotals.data === undefined
  const llmTrendFailed = llmTrend.isError && llmTrend.data === undefined
  const mcpTotalsFailed = mcpTotals.isError && mcpTotals.data === undefined
  const mcpTrendFailed = mcpTrend.isError && mcpTrend.data === undefined

  if (!me && meFailed) {
    return <LoadError message="Failed to load your account." onRetry={() => void refetchMe()} />
  }

  return (
    <div className="grid grid-cols-1 lg:grid-cols-2 gap-6">
      {meLoaded && !canViewOrgUsage && (
        <div className="lg:col-span-2">
          <h2 className="text-base font-semibold text-text-primary">Your usage</h2>
          <p className="text-sm text-text-tertiary">Requests made with your own keys</p>
        </div>
      )}

      {/* LLM panel */}
      <div className="bg-bg-secondary rounded-xl border border-border p-6 flex flex-col gap-4">
        <div className="flex items-center justify-between">
          <h3 className="text-sm font-semibold text-text-primary">LLM Usage</h3>
          <Link
            to="/usage/llm"
            className="flex items-center gap-1 text-xs text-accent hover:text-accent/80 transition-colors no-underline"
          >
            View Details
            <ArrowRightIcon />
          </Link>
        </div>

        {llmTotalsFailed ? (
          <LoadError message="Failed to load the LLM usage." onRetry={() => void llmTotals.refetch()} />
        ) : (
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <StatCard
              label="Requests 24h"
              value={llmLoading ? '...' : formatNumber(llmSummary.requests)}
              icon={<ActivityIcon />}
              iconColor="purple"
              className="p-3"
            />
            <StatCard
              label="Tokens 24h"
              value={llmLoading ? '...' : formatTokens(llmSummary.tokens)}
              icon={<SparklesIcon />}
              iconColor="blue"
              className="p-3"
            />
            <StatCard
              label="Cost 24h"
              value={llmLoading ? '...' : formatCost(llmSummary.cost)}
              icon={<CostIcon />}
              iconColor="green"
              className="p-3"
            />
          </div>
        )}

        <div>
          <p className="text-xs text-text-tertiary mb-3">Requests - last 7 days</p>
          {llmTrendFailed ? (
            <LoadError message="Failed to load the LLM requests." onRetry={() => void llmTrend.refetch()} />
          ) : (
            <AreaChart
              data={llmTrendData}
              height={140}
              formatValue={formatNumber}
            />
          )}
        </div>
      </div>

      {/* MCP panel */}
      {canViewOrgUsage && (
      <div className="bg-bg-secondary rounded-xl border border-border p-6 flex flex-col gap-4">
        <div className="flex items-center justify-between">
          <h3 className="text-sm font-semibold text-text-primary">MCP Usage</h3>
          <Link
            to="/usage/mcp"
            className="flex items-center gap-1 text-xs text-accent hover:text-accent/80 transition-colors no-underline"
          >
            View Details
            <ArrowRightIcon />
          </Link>
        </div>

        {mcpTotalsFailed ? (
          <LoadError message="Failed to load the MCP usage." onRetry={() => void mcpTotals.refetch()} />
        ) : (
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <StatCard
              label="Tool Calls 24h"
              value={mcpLoading ? '...' : formatNumber(mcpSummary.calls)}
              icon={<ToolIcon />}
              iconColor="purple"
              className="p-3"
            />
            <StatCard
              label="Success Rate"
              value={mcpLoading ? '...' : `${mcpSuccessRate.toFixed(1)}%`}
              icon={<CheckCircleIcon />}
              iconColor="green"
              className="p-3"
            />
            <StatCard
              label="Avg Duration"
              value={mcpLoading ? '...' : `${formatNumber(Math.round(mcpAvgDuration))} ms`}
              icon={<ClockIcon />}
              iconColor="blue"
              className="p-3"
            />
          </div>
        )}

        <div>
          <p className="text-xs text-text-tertiary mb-3">Tool calls - last 7 days</p>
          {mcpTrendFailed ? (
            <LoadError message="Failed to load the tool calls." onRetry={() => void mcpTrend.refetch()} />
          ) : (
            <AreaChart
              data={mcpTrendData}
              height={140}
              color="success"
              formatValue={formatNumber}
            />
          )}
        </div>
      </div>
      )}
    </div>
  )
}
