import type { ReactNode } from 'react'
import type { PIIReport, PIIReportModel, PIIReportSwitch, PIIReportTeam } from '../../../../hooks/usePIIReport'
import { cn, formatNumber } from '../../../../lib/utils'
import { Table } from '../../../ui/Table'
import type { Column } from '../../../ui/Table'
import { TYPE_LABELS } from '../typeLabels'
import {
  byExposure,
  coverageLabel,
  modelBasisText,
  neverStoredText,
  reasonText,
  requestsText,
  ruleLabel,
  setByText,
  storedFieldText,
  teamName,
  timeBucketText,
  unitText,
  utcTime,
} from './reportText'

const plural = (n: number, one: string, many = `${one}s`) => `${formatNumber(n)} ${n === 1 ? one : many}`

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

/** A statement the reader must not miss. The border and label carry it in grayscale. */
const Attention = ({ children }: { children: ReactNode }) => (
  <p className="report-keep rounded-md border-2 border-warning/60 px-3 py-2 text-sm text-text-primary">
    <strong>Please note:</strong> {children}
  </p>
)

function Facts({ items }: { items: [string, ReactNode][] }) {
  return (
    <dl className="grid grid-cols-[minmax(8rem,auto)_1fr] gap-x-4 gap-y-1 text-sm">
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

const count = <T extends { count: number }>(): Column<T> => ({
  key: 'count',
  header: 'Replacements',
  align: 'right',
  render: (row) => <span className="text-text-primary">{formatNumber(row.count)}</span>,
})

function Summary({ report }: { report: PIIReport }) {
  const { policy, models, detections, teams, counting } = report
  const enabling = teams.items.filter((t) => t.enables_pii).length
  const protection = policy.enabled.value
    ? 'Anonymization is on for the organization.'
    : enabling === 0
      ? 'Anonymization is off for the organization. Text is forwarded to the models unchanged.'
      : `Anonymization is off for the organization. ${teams.truncated ? 'At least ' : ''}${plural(enabling, 'team turns', 'teams turn')} it on for ${enabling === 1 ? 'its' : 'their'} own requests.`
  const exposure =
    models.total === 0
      ? 'No models are available to this organization.'
      : `${formatNumber(models.unprotected)} of ${plural(models.total, 'model')} may receive unprotected text.`
  return (
    <Part title="Summary">
      <ul className="report-keep list-disc space-y-1 pl-5 text-sm text-text-primary">
        <li>{protection}</li>
        <li>{exposure}</li>
        <li>
          {plural(detections.total, 'value was', 'values were')} replaced by pseudonyms in the period
          {counting.period_exceeds_retention ? ', as far as the counts are still stored' : ''}.
        </li>
      </ul>
      {counting.period_exceeds_retention && (
        <Attention>
          The period starts before the oldest counts that are kept. Counts are deleted after{' '}
          {plural(counting.retention_days, 'day')}, so the numbers below do not cover the whole period.
        </Attention>
      )}
    </Part>
  )
}

interface SettingRow {
  setting: string
  value: string
  source: string
}

function Settings({ report }: { report: PIIReport }) {
  const { policy, name_recognition } = report
  const source = (s: PIIReportSwitch) =>
    s.locked_by === 'global'
      ? 'Server configuration (the organization cannot switch it off)'
      : setByText(s.set_by)
  const onOff = (setting: string, s: PIIReportSwitch): SettingRow => ({
    setting,
    value: s.value ? 'On' : 'Off',
    source: source(s),
  })
  const rows: SettingRow[] = [
    onOff('Anonymization', policy.enabled),
    ...(['checksums', 'german_ids', 'names', 'ip_addresses'] as const).map((key) =>
      onOff(ruleLabel(key), policy.rules[key]),
    ),
    {
      setting: 'Name recognition: minimum confidence',
      value: String(policy.ner.min_score.value),
      source: setByText(policy.ner.min_score.set_by),
    },
    {
      setting: 'Name recognition: confidence for everyday words',
      value: String(policy.ner.common_word_min_score.value),
      source: setByText(policy.ner.common_word_min_score.set_by),
    },
    onOff('Name recognition: context rule', policy.ner.context_rule),
    { setting: 'Terms that are always replaced', value: formatNumber(policy.always_mask_count), source: '' },
    { setting: 'Words that names never cover', value: formatNumber(policy.never_mask_count), source: '' },
  ]
  return (
    <Part title="Effective settings">
      <Note>
        The settings that apply to the organization at the time this report was generated. When
        anonymization is on, email addresses, phone numbers and German IBANs are always detected. The
        lists of terms are shown as numbers only.
      </Note>
      <Table<SettingRow>
        compact
        columns={[
          text('setting', 'Setting', (r) => r.setting),
          text('value', 'Value', (r) => r.value),
          text('source', 'Set by', (r) => r.source),
        ]}
        data={rows}
        keyExtractor={(r) => r.setting}
      />
      <Note>
        {policy.configured
          ? `Organization policy version ${policy.version}${policy.updated_at ? `, last changed ${utcTime(policy.updated_at)}` : ''}.`
          : 'The organization has no policy of its own, so the server configuration applies.'}
        {!name_recognition.configured &&
          ' Name recognition by a model is not set up, so its three settings have no effect.'}
      </Note>
    </Part>
  )
}

function Status({ coverage }: { coverage: PIIReportModel['coverage'] }) {
  return (
    <span
      className={cn(
        'inline-block whitespace-nowrap rounded-md border px-2 py-0.5 text-xs',
        coverage === 'all' && 'border-success/50 text-success',
        coverage === 'partial' && 'border-2 border-warning font-bold text-warning',
        coverage === 'none' && 'border-2 border-error font-bold text-error',
      )}
    >
      {coverageLabel(coverage)}
    </span>
  )
}

function Explanation({ model, orgEnabled }: { model: PIIReportModel; orgEnabled: boolean }) {
  // For a single shared reason the sentence above already says it all.
  const reasons = model.unprotected_reasons.filter((r) => r !== model.reason)
  return (
    <>
      <p>{reasonText(model.reason)}</p>
      {reasons.map((r) => (
        <p key={r}>{reasonText(r)}</p>
      ))}
      {model.unprotected_targets > 0 && (
        <p>
          {formatNumber(model.unprotected_targets)} of {plural(model.targets, 'destination')} receive
          {model.unprotected_targets === 1 ? 's' : ''} the text unchanged.
        </p>
      )}
      {!orgEnabled && (
        <p>
          Where a team turns anonymization on: {coverageLabel(model.coverage_if_enabled)}.
          {model.coverage_if_enabled !== 'all' && ` ${reasonText(model.reason_if_enabled)}`}
        </p>
      )}
    </>
  )
}

function Models({ report }: { report: PIIReport }) {
  const { models, policy } = report
  return (
    <Part title="Protection per model">
      <Note>
        A destination is a server or provider that a request to the model can reach, fallbacks
        included. Models that are not or only partly anonymized are listed first. Anonymized means
        that the text is checked before it is sent, not that every personal value is found.
      </Note>
      {models.truncated && (
        <Attention>
          This list shows {formatNumber(models.items.length)} of {formatNumber(models.total)} models.
          The number of models with unprotected destinations in the summary covers all of them.
        </Attention>
      )}
      <Table<PIIReportModel>
        compact
        emptyMessage="No models are available to this organization."
        columns={[
          {
            ...text<PIIReportModel>('name', 'Model', (m) => (
              <>
                <p className="font-medium">{m.name}</p>
                <p className="text-xs text-text-tertiary">
                  {m.type}
                  {m.pattern && ', wildcard: every model name that matches this pattern'}
                </p>
                {m.fallback_models.length > 0 && (
                  <p className="text-xs text-text-tertiary">Falls back to: {m.fallback_models.join(', ')}</p>
                )}
              </>
            )),
            width: 'w-1/4',
          },
          { key: 'status', header: 'Status', render: (m) => <Status coverage={m.coverage} /> },
          {
            ...text<PIIReportModel>('why', 'Explanation', (m) => (
              <Explanation model={m} orgEnabled={policy.enabled.value} />
            )),
            width: 'w-1/2',
          },
        ]}
        data={[...models.items].sort(byExposure)}
        keyExtractor={(m) => m.name}
      />
    </Part>
  )
}

function additions(team: PIIReportTeam): string[] {
  const out: string[] = []
  if (team.enables_pii) out.push('Turns anonymization on')
  for (const rule of team.enables_rules) out.push(`Also detects: ${ruleLabel(rule)}`)
  if (team.min_score !== undefined) out.push(`Name recognition from confidence ${team.min_score}`)
  if (team.common_word_min_score !== undefined) {
    out.push(`Everyday words as names from confidence ${team.common_word_min_score}`)
  }
  if (team.always_mask_added > 0) {
    out.push(plural(team.always_mask_added, 'additional term is', 'additional terms are') + ' always replaced')
  }
  return out
}

function Teams({ report }: { report: PIIReport }) {
  const { teams } = report
  return (
    <Part title="Teams with their own policy">
      {teams.total === 0 ? (
        <Note>No team has its own policy. Every team follows the organization settings.</Note>
      ) : (
        <>
          <Note>A team can only be stricter than the organization, never more lenient.</Note>
          {teams.truncated && (
            <Attention>
              This list shows {formatNumber(teams.items.length)} of {formatNumber(teams.total)} teams.
            </Attention>
          )}
          <Table<PIIReportTeam>
            compact
            columns={[
              { ...text<PIIReportTeam>('team', 'Team', teamName), width: 'w-2/5' },
              text('enabled', 'Anonymization', (t) => (t.enabled ? 'On' : 'Off')),
              text('adds', 'Adds to the organization settings', (t) => {
                const list = additions(t)
                if (list.length === 0) return 'Nothing'
                return list.map((line) => <p key={line}>{line}</p>)
              }),
            ]}
            data={teams.items}
            keyExtractor={(t) => t.team_id}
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
  const d = report.detections
  return (
    <Part title="Replaced values">
      {d.total === 0 ? (
        <Note>
          No values were replaced in this period. This does not show that no personal data was sent.
        </Note>
      ) : (
        <>
          <Note>{plural(d.total, 'replacement')} in total.</Note>
          <Table<TypeRow>
            compact
            columns={[text('type', 'Type of value', (r) => TYPE_LABELS[r.type] ?? r.type), count()]}
            data={d.by_type}
            keyExtractor={(r) => r.type}
          />
          {d.teams_truncated && (
            <Attention>Only the {formatNumber(d.by_team.length)} teams with the most replacements are listed.</Attention>
          )}
          <Table<TeamRow>
            compact
            columns={[text('team', 'Team', (r) => `${teamName(r)}${r.deleted ? ' (deleted)' : ''}`), count()]}
            data={d.by_team}
            keyExtractor={(r) => r.team_id}
          />
          {d.models_truncated && (
            <Attention>Only the {formatNumber(d.by_model.length)} models with the most replacements are listed.</Attention>
          )}
          <Table<ModelRow>
            compact
            columns={[text('model', 'Model', (r) => r.model), count()]}
            data={d.by_model}
            keyExtractor={(r) => r.model}
          />
        </>
      )}
    </Part>
  )
}

function NameRecognition({ report }: { report: PIIReport }) {
  const n = report.name_recognition
  return (
    <Part title="Name recognition model">
      {!n.configured ? (
        <Note>
          No model for recognizing names is set up. Names are only found by rules and word lists.
        </Note>
      ) : (
        <div className="report-keep space-y-3">
          <Facts
            items={[
              [
                'Model',
                n.source === 'custom' ? 'A model provided by the operator of this installation' : (n.model_id ?? ''),
              ],
              ...(n.digest ? ([['Digest', <span className="font-mono text-xs">{n.digest}</span>]] as [string, ReactNode][]) : []),
            ]}
          />
          <Note>This says that the model is set up, not that it was running during the period.</Note>
        </div>
      )}
    </Part>
  )
}

function Method({ report }: { report: PIIReport }) {
  const c = report.counting
  return (
    <>
      <Part title="What is counted">
        <ul className="report-keep list-disc space-y-1 pl-5 text-sm text-text-primary">
          <li>{unitText(c.unit)}</li>
          <li>
            {c.repeats_counted
              ? 'A value that occurs several times, or is sent again, is counted each time.'
              : 'A repeated value is counted once.'}
          </li>
          <li>{requestsText(c.requests)}</li>
          <li>{timeBucketText(c.time_bucket)}</li>
          <li>{modelBasisText(c.model_basis)}</li>
          <li>Stored per count: {c.stored_fields.map(storedFieldText).join(', ')}.</li>
          <li>
            {c.retention_days === 0
              ? 'Counts are kept without a time limit.'
              : `Counts are deleted after ${plural(c.retention_days, 'day')}.`}
          </li>
        </ul>
      </Part>
      <Part title="What is never stored">
        <ul className="report-keep list-disc space-y-1 pl-5 text-sm text-text-primary">
          {c.never_stored.map((value) => (
            <li key={value}>{neverStoredText(value)}</li>
          ))}
        </ul>
      </Part>
      <Part title="What this report does not prove">
        <ul className="report-keep list-disc space-y-1 pl-5 text-sm text-text-primary">
          <li>
            It describes the configuration when it was generated, not at the time of the requests in the
            period. Policies, models and licenses may have changed in between.
          </li>
          <li>
            A count shows that values were replaced, not that every value was found. Zero replacements do
            not mean that no personal data was sent.
          </li>
          <li>
            Anonymized does not cover what detection misses, reasoning blocks that pass through
            unchanged, or how a provider handles the data.
          </li>
          <li>It covers requests to language models through this proxy only, not tool calls over MCP.</li>
          <li>
            Name recognition that is set up may not have been running. Requests that need it are refused
            while it is down.
          </li>
          <li>It reflects this installation. Other installations can be configured differently.</li>
          <li>
            It is not a certificate and no legal assessment. The software is designed to support GDPR
            compliance work.
          </li>
        </ul>
      </Part>
    </>
  )
}

/** The report as it is read on screen and on paper. It holds no terms or values. */
export function ReportDocument({ report }: { report: PIIReport }) {
  return (
    <article className="print-report space-y-8 rounded-xl border border-border bg-bg-secondary p-6 print:border-0 print:p-0">
      <header className="space-y-3">
        <h2 className="text-xl font-bold text-text-primary">Data protection report</h2>
        <Note>
          VoidLLM is a proxy between applications and language models. It can replace personal data in
          requests with pseudonyms before they are sent, and put the original values back into the
          answer. This report shows how that is set up for one organization and what was replaced.
        </Note>
        <Facts
          items={[
            ['Organization', report.org.name],
            ['Period', `${utcTime(report.period.from)} up to ${utcTime(report.period.to)}`],
            ['Generated', utcTime(report.generated_at)],
            ['VoidLLM version', report.version],
          ]}
        />
      </header>
      <Summary report={report} />
      <Settings report={report} />
      <Models report={report} />
      <Teams report={report} />
      <Counts report={report} />
      <NameRecognition report={report} />
      <Method report={report} />
    </article>
  )
}
