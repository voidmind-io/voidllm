// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import type { ReactNode } from 'react'
import type { PIIReport, PIIReportModel, PIIReportSwitch, PIIReportTeam } from '../../../../hooks/usePIIReport'
import { cn } from '../../../../lib/utils'
import { Table } from '../../../ui/Table'
import type { Column } from '../../../ui/Table'
import { useReportTexts } from './locale'
import type { ReportMessages } from './locale'

function Part({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section aria-label={title} className="space-y-3">
      <h3 className="text-base font-semibold text-text-primary">{title}</h3>
      {children}
    </section>
  )
}

const Note = ({ children }: { children: ReactNode }) => (
  <p className="text-sm text-text-secondary">{children}</p>
)

const Bullets = ({ items, keep = true }: { items: ReactNode[]; keep?: boolean }) => (
  <ul className={cn('list-disc space-y-1 pl-5 text-sm text-text-primary wrap-anywhere', keep && 'report-keep')}>
    {items.map((item, i) => (
      <li key={i}>{item}</li>
    ))}
  </ul>
)

/** A statement the reader must not miss. The border and label carry it in grayscale. */
function Attention({ label, children }: { label?: string; children: ReactNode }) {
  const t = useReportTexts()
  return (
    <p className="report-keep rounded-md border-2 border-warning/60 px-3 py-2 text-sm text-text-primary">
      <strong>{label ?? t.attention}</strong> {children}
    </p>
  )
}

function Facts({ items }: { items: [string, ReactNode][] }) {
  return (
    <dl className="grid grid-cols-[minmax(8rem,auto)_minmax(0,1fr)] gap-x-4 gap-y-1 text-sm">
      {items.map(([term, value]) => (
        <div key={term} className="contents">
          <dt className="text-text-tertiary">{term}</dt>
          <dd className="text-text-primary wrap-anywhere">{value}</dd>
        </div>
      ))}
    </dl>
  )
}

const text = <T,>(key: string, header: string, render: (row: T) => ReactNode): Column<T> => ({
  key,
  header,
  render: (row) => <div className="text-text-primary wrap-anywhere">{render(row)}</div>,
})

const replacements = <T extends { count: number }>(t: ReportMessages): Column<T> => ({
  key: 'count',
  header: t.counts.replacements,
  align: 'right',
  width: 'whitespace-nowrap',
  render: (row) => <span className="text-text-primary">{t.format.number(row.count)}</span>,
})

const emptyPeriod = (report: PIIReport) => Date.parse(report.period.from) >= Date.parse(report.period.to)

function Summary({ report }: { report: PIIReport }) {
  const t = useReportTexts()
  const { policy, models, detections, teams, counting } = report
  const s = t.summary
  const protection = policy.unreadable
    ? t.unreadable.protection
    : policy.enabled.value
      ? s.on
      : teams.enabling_pii === 0
        ? s.off
        : s.offWithTeams(teams.enabling_pii)
  const lines = [protection]
  if (models.total === 0) lines.push(s.noModels)
  else {
    lines.push(
      s.external(models.unprotected_external, models.total),
      s.privateOnly(models.unprotected_private_only, models.total),
    )
    if (models.not_reachable > 0) lines.push(s.notReachable(models.not_reachable))
  }
  lines.push(
    emptyPeriod(report) ? s.emptyPeriod : s.replaced(detections.total, counting.period_exceeds_retention),
  )
  return (
    <Part title={s.title}>
      <Bullets items={lines} />
      {counting.period_exceeds_retention && <Attention>{s.beyondRetention(counting.retention_days)}</Attention>}
    </Part>
  )
}

interface SettingRow {
  setting: string
  value: string
  source: string
}

function Settings({ report }: { report: PIIReport }) {
  const t = useReportTexts()
  const { policy, name_recognition } = report
  const s = t.settings
  const source = (v: PIIReportSwitch) => (v.locked_by === 'global' ? s.locked : s.setBy(v.set_by))
  const onOff = (setting: string, v: PIIReportSwitch): SettingRow => ({
    setting,
    value: v.value ? s.on : s.off,
    source: source(v),
  })
  const idleExemptions = !policy.never_mask_active && policy.never_mask_count > 0
  const rows: SettingRow[] = [
    onOff(s.pseudonymization, policy.enabled),
    ...(['checksums', 'german_ids', 'names', 'ip_addresses'] as const).map((key) =>
      onOff(s.rule(key), policy.rules[key]),
    ),
    {
      setting: s.minScore,
      value: t.format.number(policy.ner.min_score.value),
      source: s.setBy(policy.ner.min_score.set_by),
    },
    {
      setting: s.commonWordMinScore,
      value: t.format.number(policy.ner.common_word_min_score.value),
      source: s.setBy(policy.ner.common_word_min_score.set_by),
    },
    onOff(s.contextRule, policy.ner.context_rule),
    { setting: s.alwaysMask, value: t.format.number(policy.always_mask_count), source: '' },
    {
      setting: s.neverMask,
      value: idleExemptions ? s.noEffect(policy.never_mask_count) : t.format.number(policy.never_mask_count),
      source: '',
    },
  ]
  return (
    <Part title={s.title}>
      <Note>{s.note}</Note>
      <Table<SettingRow>
        compact
        columns={[
          text('setting', s.setting, (r) => r.setting),
          text('value', s.value, (r) => r.value),
          text('source', s.source, (r) => r.source),
        ]}
        data={rows}
        keyExtractor={(r) => r.setting}
      />
      <Note>
        {policy.unreadable
          ? t.unreadable.settings
          : policy.configured
            ? s.version(policy.version, policy.updated_at)
            : s.noPolicy}
        {!name_recognition.configured && ` ${s.noModel}`}
        {idleExemptions && ` ${s.neverMaskNote}`}
      </Note>
    </Part>
  )
}

type FormatOnly = PIIReport['detectors']['format_only'][number]

function Detectors({ report }: { report: PIIReport }) {
  const t = useReportTexts()
  const { detectors, policy } = report
  const d = t.detectors
  return (
    <Part title={d.title}>
      <Note>{d.alwaysOn}:</Note>
      <Bullets items={detectors.always_on.map(d.alwaysOnItem)} />
      <Note>{d.formatOnlyNote}</Note>
      <Table<FormatOnly>
        compact
        columns={[
          { ...text<FormatOnly>('detector', d.detector, (r) => d.formatOnlyItem(r.id)), width: 'w-2/5' },
          {
            ...text<FormatOnly>('condition', d.condition, (r) => d.conditionItem(r.active_when_off)),
            width: 'w-2/5',
          },
          text('state', d.state, (r) => {
            if (!policy.enabled.value) return d.pseudonymizationOff
            return detectors.active_format_only.includes(r.id) ? <strong>{d.active}</strong> : d.inactive
          }),
        ]}
        data={detectors.format_only}
        keyExtractor={(r) => r.id}
      />
      <Facts
        items={[
          [d.customPatterns, d.number(detectors.custom_patterns_count)],
          [d.packs, detectors.word_list_packs.length === 0 ? d.none : d.listOf(detectors.word_list_packs.map(d.pack))],
          [d.customLists, d.number(detectors.custom_word_lists_count)],
        ]}
      />
    </Part>
  )
}

function Status({ coverage }: { coverage: string }) {
  const t = useReportTexts()
  return (
    <span
      className={cn(
        'inline-block rounded-md border px-2 py-0.5 text-xs',
        // Only the one known protected state looks protected.
        coverage === 'all' && 'whitespace-nowrap border-success/50 text-success',
        coverage === 'partial' && 'border-2 border-warning font-bold text-warning',
        coverage === 'none' && 'border-2 border-error font-bold text-error',
        !['all', 'partial', 'none'].includes(coverage) && 'border-dashed border-border text-text-primary',
      )}
    >
      {t.models.coverage(coverage)}
    </span>
  )
}

/** The words for a state and its reason. "ok" only goes with full coverage. */
const reasonOf = (t: ReportMessages, coverage: string, reason: string) =>
  reason === 'ok' && coverage !== 'all' ? t.models.unknownReason(reason) : t.models.reason(reason)

function Explanation({ model, orgEnabled }: { model: PIIReportModel; orgEnabled: boolean }) {
  const t = useReportTexts()
  const m = t.models
  // For a single shared reason the sentence above already says it all.
  const others = model.unprotected_reasons.filter((r) => r !== model.reason)
  return (
    <>
      <p>{reasonOf(t, model.coverage, model.reason)}</p>
      {others.map((r) => (
        <p key={r}>{m.reason(r)}</p>
      ))}
      {model.unprotected_targets > 0 && (
        <>
          {model.coverage !== 'none' && <p>{m.unchanged(model.unprotected_targets, model.targets)}</p>}
          <p>{m.where(model.unprotected_external_targets, model.unprotected_private_targets)}</p>
        </>
      )}
      {!orgEnabled && model.coverage !== 'not_reachable' && (
        <p>
          {m.ifTeam(model.coverage_if_enabled)}
          {model.coverage_if_enabled !== 'all' &&
            ` ${reasonOf(t, model.coverage_if_enabled, model.reason_if_enabled)}`}
        </p>
      )}
    </>
  )
}

function Models({ report }: { report: PIIReport }) {
  const t = useReportTexts()
  const { models, policy } = report
  const m = t.models
  return (
    <Part title={m.title}>
      <Note>{m.note}</Note>
      {models.truncated && <Attention>{m.truncated(models.items.length, models.total)}</Attention>}
      <Table<PIIReportModel>
        compact
        emptyMessage={m.empty}
        columns={[
          {
            ...text<PIIReportModel>('name', m.model, (row) => (
              <>
                <p className="font-medium">{row.name}</p>
                <p className="text-xs text-text-tertiary">
                  {m.type(row.type)}
                  {row.pattern && `, ${m.wildcard}`}
                </p>
                {row.fallback_models.length > 0 && (
                  <p className="text-xs text-text-tertiary">{m.fallbacks(row.fallback_models)}</p>
                )}
              </>
            )),
            width: 'w-[30%]',
          },
          { key: 'status', header: m.status, render: (row) => <Status coverage={row.coverage} /> },
          {
            ...text<PIIReportModel>('why', m.explanation, (row) => (
              <Explanation model={row} orgEnabled={policy.enabled.value} />
            )),
            width: 'w-[45%]',
          },
        ]}
        // The server orders by exposure.
        data={models.items}
        keyExtractor={(row) => row.name}
      />
    </Part>
  )
}

function additions(t: ReportMessages, team: PIIReportTeam): string[] {
  const s = t.teams
  const out: string[] = []
  if (team.enables_pii) out.push(s.turnsOn)
  out.push(...team.enables_rules.map(s.alsoDetects))
  if (team.min_score !== undefined) out.push(s.minScore(team.min_score))
  if (team.common_word_min_score !== undefined) out.push(s.commonWordMinScore(team.common_word_min_score))
  if (team.always_mask_added > 0) out.push(s.alwaysMask(team.always_mask_added))
  return out
}

function Teams({ report }: { report: PIIReport }) {
  const t = useReportTexts()
  const { teams, detections, policy } = report
  const s = t.teams
  const unreadable = teams.unreadable_team_ids ?? []
  // The total counts them; the table lists readable policies only.
  const readable = teams.total - unreadable.length
  // The server sends ids only; a team with replacements in the period has its name there.
  const named = (id: string) => {
    const name = detections.by_team.find((row) => row.team_id === id)?.name
    return name ? `${name} (${id})` : id
  }
  return (
    <Part title={s.title}>
      {unreadable.length > 0 && (
        <>
          <Attention>
            {t.unreadable.teamList}
            {teams.truncated && ` ${t.unreadable.incomplete}`}
          </Attention>
          <Bullets items={unreadable.map(named)} />
        </>
      )}
      {policy.unreadable ? (
        <Note>{t.unreadable.teamsHidden}</Note>
      ) : teams.total === 0 ? (
        <Note>{s.none}</Note>
      ) : readable <= 0 ? null : (
        <>
          <Note>{s.note}</Note>
          {teams.truncated && teams.items.length < readable && (
            <Attention>{s.truncated(teams.items.length, teams.total)}</Attention>
          )}
          <Table<PIIReportTeam>
            compact
            columns={[
              { ...text<PIIReportTeam>('team', s.team, t.teamName), width: 'w-2/5' },
              {
                ...text<PIIReportTeam>('enabled', s.state, (row) => (row.enabled ? t.settings.on : t.settings.off)),
                width: 'whitespace-nowrap',
              },
              text('adds', s.adds, (row) => {
                const lines = additions(t, row)
                if (lines.length === 0) return s.nothing
                return lines.map((line) => <p key={line}>{line}</p>)
              }),
            ]}
            data={teams.items}
            keyExtractor={(row) => row.team_id}
          />
        </>
      )}
    </Part>
  )
}

type TypeRow = PIIReport['detections']['by_type'][number]
type TeamRow = PIIReport['detections']['by_team'][number]
type ModelRow = PIIReport['detections']['by_model'][number]

function Counts({ report }: { report: PIIReport }) {
  const t = useReportTexts()
  const d = report.detections
  const s = t.counts
  return (
    <Part title={s.title}>
      {emptyPeriod(report) ? (
        <Note>{t.summary.emptyPeriod}</Note>
      ) : d.total === 0 ? (
        <Note>{s.none}</Note>
      ) : (
        <>
          <Note>{s.total(d.total)}</Note>
          <Table<TypeRow>
            compact
            columns={[text('type', s.type, (r) => s.typeName(r.type)), replacements(t)]}
            data={d.by_type}
            keyExtractor={(r) => r.type}
          />
          {d.teams_truncated && <Attention>{s.teamsTruncated(d.by_team.length)}</Attention>}
          <Table<TeamRow>
            compact
            columns={[
              text('team', s.team, (r) => (r.deleted ? s.deleted(t.teamName(r)) : t.teamName(r))),
              replacements(t),
            ]}
            data={d.by_team}
            keyExtractor={(r) => r.team_id}
          />
          {d.models_truncated && <Attention>{s.modelsTruncated(d.by_model.length)}</Attention>}
          <Table<ModelRow>
            compact
            columns={[text('model', s.model, (r) => r.model), replacements(t)]}
            data={d.by_model}
            keyExtractor={(r) => r.model}
          />
        </>
      )}
    </Part>
  )
}

function NameRecognition({ report }: { report: PIIReport }) {
  const t = useReportTexts()
  const n = report.name_recognition
  const s = t.nameModel
  // Only a known kind of source is described by what the server says about it.
  const catalog = n.source === 'catalog'
  const model = catalog
    ? (n.model_id ?? s.unnamed)
    : n.source === 'custom'
      ? s.custom
      : s.unknownSource(n.source ?? '-')
  const facts: [string, ReactNode][] = [[s.model, model]]
  if (n.runs_as) facts.push([s.runsAs, s.runsAsValue(n.runs_as)])
  if (catalog && n.digest) facts.push([s.digest, <span className="font-mono text-xs">{n.digest}</span>])
  return (
    <Part title={s.title}>
      {!n.configured ? (
        <Note>{s.none(report.policy.rules.names.value)}</Note>
      ) : (
        <div className="report-keep space-y-3">
          <Facts items={facts} />
          <Note>{s.note}</Note>
        </div>
      )}
    </Part>
  )
}

function Method({ report }: { report: PIIReport }) {
  const t = useReportTexts()
  const c = report.counting
  const l = report.limits
  const s = t.counted
  return (
    <>
      <Part title={s.title}>
        <Bullets
          items={[
            s.unit(c.unit),
            s.repeats(c.repeats_counted),
            s.requests(c.requests),
            s.bucket(c.time_bucket),
            s.basis(c.model_basis),
            s.accuracy(l.counts),
            s.inFlight,
            s.stored(c.stored_fields),
            s.retention(c.retention_days),
          ]}
        />
      </Part>
      <Part title={t.neverStored.title}>
        <Bullets items={c.never_stored.map(t.neverStored.item)} />
      </Part>
      <Part title={t.limits.title}>
        <Bullets
          items={[
            t.limits.time,
            t.limits.detection,
            t.limits.pseudonymized,
            t.limits.targets(l.targets_basis),
            t.limits.addresses,
            t.limits.endpoints(l.coverage_endpoints),
            ...(l.wildcard_names_reroutable ? [t.limits.wildcard] : []),
            t.limits.fileUploads(l.file_uploads_covered),
            t.limits.mcp(l.mcp_covered),
            t.limits.running,
            t.limits.instance,
            t.limits.legal,
          ]}
        />
      </Part>
    </>
  )
}

/** The report as it is read on screen and on paper. It holds no terms or values. */
export function ReportDocument({ report }: { report: PIIReport }) {
  const t = useReportTexts()
  const h = t.head
  return (
    <article lang={t.lang} className="print-report space-y-8 rounded-xl border border-border bg-bg-secondary p-6 print:border-0 print:p-0">
      {!report.stored_policies_match && (
        <Attention label={t.mismatch.title}>{t.mismatch.text}</Attention>
      )}
      {(report.policy.unreadable || (report.teams.unreadable_team_ids?.length ?? 0) > 0) && (
        <Attention label={t.unreadable.title}>
          {report.policy.unreadable
            ? t.unreadable.org
            : t.unreadable.teams(report.teams.unreadable_team_ids?.length ?? 0)}
        </Attention>
      )}
      <header className="space-y-3">
        <h2 className="text-xl font-bold text-text-primary">{h.title}</h2>
        <Note>{h.intro}</Note>
        <Facts
          items={[
            [h.organization, report.org.name],
            [h.period, h.range(report.period.from, report.period.to)],
            [h.generated, t.format.time(report.generated_at)],
            [h.version, report.version],
          ]}
        />
      </header>
      <Summary report={report} />
      <Settings report={report} />
      <Detectors report={report} />
      <Models report={report} />
      <Teams report={report} />
      <Counts report={report} />
      <NameRecognition report={report} />
      <Method report={report} />
    </article>
  )
}
