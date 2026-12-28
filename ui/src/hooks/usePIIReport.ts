// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { useMutation, useQuery } from '@tanstack/react-query'
import apiClient, { apiDownload } from '../api/client'
import { resolvePeriod } from '../lib/reportPeriod'
import type { ReportPeriod } from '../lib/reportPeriod'

export interface PIIReportSwitch {
  value: boolean
  set_by: 'global' | 'org'
  locked_by?: 'global'
}

export interface PIIReportScore {
  value: number
  set_by: 'global' | 'org'
}

export interface PIIReportTeam {
  team_id: string
  name: string
  enabled: boolean
  enables_pii: boolean
  enables_rules: string[]
  min_score?: number
  common_word_min_score?: number
  always_mask_added: number
}

/** A newer server may send further values, so none may be assumed to mean protection. */
export type PIICoverage = 'all' | 'partial' | 'none' | 'not_reachable' | (string & {})

export interface PIIReportModel {
  name: string
  type: string
  pattern: boolean
  coverage: PIICoverage
  reason: string
  unprotected: boolean
  targets: number
  unprotected_targets: number
  unprotected_private_targets: number
  unprotected_external_targets: number
  unprotected_reasons: string[]
  fallback_models: string[]
  coverage_if_enabled: PIICoverage
  reason_if_enabled: string
}

export interface PIIReport {
  org: { id: string; name: string }
  period: { from: string; to: string }
  generated_at: string
  version: string
  /** False when the database holds other policies than the instance enforces. */
  stored_policies_match: boolean
  detectors: {
    always_on: string[]
    format_only: { id: string; active_when_off: string[] }[]
    active_format_only: string[]
    custom_patterns_count: number
    word_list_packs: string[]
    custom_word_lists_count: number
  }
  limits: {
    counts: string
    targets_basis: string
    coverage_endpoints: string[]
    wildcard_names_reroutable: boolean
    file_uploads_covered: boolean
    mcp_covered: boolean
  }
  policy: {
    enabled: PIIReportSwitch
    rules: Record<'checksums' | 'german_ids' | 'names' | 'ip_addresses', PIIReportSwitch>
    ner: {
      min_score: PIIReportScore
      common_word_min_score: PIIReportScore
      context_rule: PIIReportSwitch
    }
    always_mask_count: number
    never_mask_count: number
    never_mask_active: boolean
    configured: boolean
    version: number
    updated_at?: string
    /**
     * The organization policy cannot be read: requests that need the filter are
     * refused, and the other fields describe the server configuration.
     */
    unreadable?: boolean
  }
  teams: {
    total: number
    enabling_pii: number
    truncated: boolean
    items: PIIReportTeam[]
    /** Teams whose stored policy cannot be read. */
    unreadable_team_ids?: string[]
  }
  models: {
    total: number
    unprotected: number
    unprotected_external: number
    unprotected_private_only: number
    not_reachable: number
    truncated: boolean
    items: PIIReportModel[]
  }
  detections: {
    total: number
    by_type: { type: string; count: number }[]
    by_team: { team_id: string; name: string; deleted: boolean; count: number }[]
    by_model: { model: string; count: number }[]
    teams_truncated: boolean
    models_truncated: boolean
  }
  name_recognition: {
    configured: boolean
    source?: 'catalog' | 'custom' | (string & {})
    model_id?: string
    digest?: string
    runs_as?: 'process_group' | 'own_service' | (string & {})
  }
  counting: {
    unit: string
    repeats_counted: boolean
    requests: string
    time_bucket: string
    model_basis: string
    stored_fields: string[]
    never_stored: string[]
    retention_days: number
    period_exceeds_retention: boolean
  }
}

/** Both endpoints read the whole period, which can take longer than other requests. */
const REPORT_TIMEOUT_MS = 60_000

const reportPath = (orgId: string, file: 'report' | 'report.csv', range: { from: string; to: string }) =>
  `/orgs/${orgId}/pii/${file}?${new URLSearchParams(range).toString()}`

/**
 * The report of one organization and period. It is a snapshot: it is built
 * anew on each visit and does not change while it is on screen.
 */
export function usePIIReport(orgId: string, period: ReportPeriod | null) {
  return useQuery({
    queryKey: ['pii-report', orgId, period],
    queryFn: ({ signal }) => {
      // The query is disabled without a period.
      const range = resolvePeriod(period as ReportPeriod)
      return apiClient<PIIReport>(reportPath(orgId, 'report', range), {
        signal,
        timeoutMs: REPORT_TIMEOUT_MS,
      })
    },
    enabled: !!orgId && period !== null,
    staleTime: Infinity,
    gcTime: 0,
  })
}

/** Fetches the CSV export of exactly the period a report shows. */
export function useDownloadPIIReportCSV(orgId: string) {
  return useMutation({
    mutationFn: (range: { from: string; to: string }) =>
      apiDownload(reportPath(orgId, 'report.csv', range), { timeoutMs: REPORT_TIMEOUT_MS }),
  })
}
