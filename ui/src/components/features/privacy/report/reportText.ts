import type { PIICoverage, PIIReportModel } from '../../../../hooks/usePIIReport'
import { shortenId } from '../../../../lib/utils'

/*
 * Plain language for the stable values of the report. A value this version does
 * not know is shown as it is rather than hidden.
 */

const known = (labels: Record<string, string>) => (value: string) =>
  Object.hasOwn(labels, value) ? labels[value] : value

export const coverageLabel = known({
  all: 'Anonymized',
  partial: 'Partly anonymized',
  none: 'Not anonymized',
})

export const reasonText = known({
  ok: 'Every destination that can receive a request anonymizes the text.',
  partial: 'Some destinations that can receive a request get the text unchanged.',
  pii_disabled: 'Anonymization is switched off.',
  model_private: 'Private destination, where anonymization is off unless the server configuration turns it on.',
  pii_filter_off: 'Anonymization is switched off for this destination in the server configuration.',
  mixed_off: 'No destination anonymizes the text, for different reasons.',
})

/** Sort rank: what needs attention comes first. */
const COVERAGE_RANK: Record<PIICoverage, number> = { none: 0, partial: 1, all: 2 }

export const byExposure = (a: PIIReportModel, b: PIIReportModel) =>
  COVERAGE_RANK[a.coverage] - COVERAGE_RANK[b.coverage]

export const ruleLabel = known({
  checksums: 'Checksum-verified IBANs and payment cards',
  german_ids: 'German, Swiss and Austrian identifiers',
  names: 'Person names found by rules',
  ip_addresses: 'IP addresses',
})

export const setByText = known({
  global: 'Server configuration',
  org: 'Organization policy',
})

export const storedFieldText = known({
  org_id: 'organization',
  team_id: 'team',
  model: 'model',
  type: 'type of value',
  hour: 'hour (UTC)',
  count: 'number of replacements',
})

export const neverStoredText = known({
  original_values: 'the replaced values',
  pseudonyms: 'the pseudonyms that replaced them',
  text: 'prompts or responses',
  positions: 'where in a text a value stood',
  request_ids: 'which request a count came from',
})

export const unitText = known({ replaced_values: 'Each value that was replaced by a pseudonym.' })

export const requestsText = known({
  forwarded_successful: 'Only requests that were forwarded to a model and succeeded.',
})

export const timeBucketText = known({ utc_hour: 'Counts are kept per hour, in UTC.' })

export const modelBasisText = known({
  configured_model_entry: 'Under the configured model entry, which for a wildcard model is the pattern.',
})

export const teamName = (team: { team_id: string; name: string }) => {
  if (team.name !== '') return team.name
  return team.team_id === '' ? 'No team' : `Unnamed team (${shortenId(team.team_id)})`
}

/** "2026-12-22 14:03 UTC", independent of the reader's time zone. */
export const utcTime = (iso: string) => {
  const date = new Date(iso)
  return Number.isNaN(date.getTime()) ? iso : `${date.toISOString().slice(0, 16).replace('T', ' ')} UTC`
}
