// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { useEffect, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import type { PIIScope, PIIStatsResponse } from '../../../hooks/usePIIPolicy'
import { usePIIStats } from '../../../hooks/usePIIPolicy'
import { useTeamNames } from '../../../hooks/useTeams'
import { ApiError } from '../../../api/client'
import { Button } from '../../ui/Button'
import { AreaChart } from '../../ui/charts'
import { StatCard } from '../../ui/StatCard'
import { Table } from '../../ui/Table'
import type { Column } from '../../ui/Table'
import { cn, formatNumber, shortenId } from '../../../lib/utils'
import { Section } from './Section'
import { LoadError } from './LoadError'
import { Upgrade } from './Upgrade'
import { TYPE_LABELS } from './typeLabels'

const TIME_RANGES = ['24h', '7d', '30d', '90d'] as const
type TimeRange = (typeof TIME_RANGES)[number]

type Row = PIIStatsResponse['totals'][number]

/** One point per UTC day of the range, days without replacements as zero. */
function dailySeries(stats: PIIStatsResponse): { label: string; value: number }[] {
  const byDay = new Map<string, number>()
  for (const d of stats.daily) byDay.set(d.day, (byDay.get(d.day) ?? 0) + d.count)
  const series: { label: string; value: number }[] = []
  const day = new Date(stats.from)
  day.setUTCHours(0, 0, 0, 0)
  const end = new Date(stats.to).getTime()
  while (day.getTime() < end) {
    const key = day.toISOString().slice(0, 10)
    series.push({ label: key.slice(5), value: byDay.get(key) ?? 0 })
    day.setUTCDate(day.getUTCDate() + 1)
  }
  return series
}

function columns(header: string, label: (key: string) => string): Column<Row>[] {
  return [
    { key: 'key', header, render: (row) => <span className="text-text-primary">{label(row.key)}</span> },
    {
      key: 'count',
      header: 'Replacements',
      align: 'right',
      render: (row) => <span className="text-text-secondary">{formatNumber(row.count)}</span>,
    },
  ]
}

const pill = (selected: boolean) =>
  cn(
    'rounded-md px-3 py-1.5 text-sm font-medium transition-colors focus:outline-none focus:ring-2 focus:ring-accent',
    selected ? 'bg-bg-secondary text-text-primary shadow-sm' : 'text-text-tertiary hover:text-text-secondary',
  )

export interface PIIStatsSectionProps {
  scope: PIIScope
  id: string
  /** Called when the server reports that the license does not cover statistics. */
  onUnavailable: () => void
}

export function PIIStatsSection({ scope, id, onUnavailable }: PIIStatsSectionProps) {
  const navigate = useNavigate()
  const [range, setRange] = useState<TimeRange>('30d')
  const [orgGroup, setOrgGroup] = useState<'team' | 'model'>('team')
  const group = scope === 'org' ? orgGroup : 'model'

  const byType = usePIIStats(scope, id, range, 'type')
  const byGroup = usePIIStats(scope, id, range, group)
  const teamNames = useTeamNames(id, scope === 'org')

  const failure = byType.error ?? byGroup.error
  const unavailable = failure instanceof ApiError && failure.code === 'feature_unavailable'
  useEffect(() => {
    if (unavailable) onUnavailable()
    // The callback is new on every render; only the failure should trigger it.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [failure])

  const groupLabel = (key: string) => {
    if (group === 'model') return key
    if (key === '') return 'No team'
    return teamNames.data?.[key] ?? shortenId(key)
  }

  function body() {
    if (byType.isError || byGroup.isError) {
      return (
        <LoadError
          message="Failed to load statistics."
          onRetry={() => {
            void byType.refetch()
            void byGroup.refetch()
          }}
        />
      )
    }
    if (!byType.data || !byGroup.data) {
      return <div aria-label="Loading statistics" className="h-48 animate-pulse rounded-lg bg-bg-tertiary" />
    }
    if (byType.data.total === 0) {
      return <p className="py-8 text-center text-sm text-text-tertiary">Nothing was replaced in this period.</p>
    }
    return (
      <>
        <StatCard label="Values replaced" value={formatNumber(byType.data.total)} />
        {/* One or two days make no useful curve. */}
        {range !== '24h' && (
          <AreaChart data={dailySeries(byType.data)} height={200} formatValue={formatNumber} />
        )}
        <Table<Row>
          columns={columns('Type', (key) => TYPE_LABELS[key] ?? key)}
          data={byType.data.totals}
          keyExtractor={(row) => row.key}
        />
        {scope === 'org' && (
          <div role="group" aria-label="Group by" className="inline-flex gap-1 rounded-lg bg-bg-tertiary p-1">
            {(['team', 'model'] as const).map((g) => (
              <button
                key={g}
                type="button"
                aria-pressed={orgGroup === g}
                onClick={() => setOrgGroup(g)}
                className={pill(orgGroup === g)}
              >
                {g === 'team' ? 'By team' : 'By model'}
              </button>
            ))}
          </div>
        )}
        <Table<Row>
          columns={columns(group === 'team' ? 'Team' : 'Model', groupLabel)}
          data={byGroup.data.totals}
          keyExtractor={(row) => row.key}
        />
      </>
    )
  }

  if (unavailable) return <Upgrade />

  return (
    <Section
      title="Statistics"
      description="Only counts are stored, never the detected values. Days are in UTC."
    >
      <div role="group" aria-label="Period" className="inline-flex gap-1 rounded-lg bg-bg-tertiary p-1">
        {TIME_RANGES.map((r) => (
          <button key={r} type="button" aria-pressed={range === r} onClick={() => setRange(r)} className={pill(range === r)}>
            {r}
          </button>
        ))}
      </div>
      {body()}
      {scope === 'org' && (
        <div>
          <Button variant="secondary" size="sm" onClick={() => void navigate('report?range=30d')}>
            Data protection report
          </Button>
        </div>
      )}
    </Section>
  )
}
