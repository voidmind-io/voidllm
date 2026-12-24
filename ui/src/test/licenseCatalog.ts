import type { LicenseFeature } from '../hooks/useLicense'

const ENTRIES: [string, string, string][] = [
  ['llm_proxy', 'LLM proxy for all providers', 'community'],
  ['pii_masking', 'PII masking', 'community'],
  ['usage_export', 'Usage export (CSV and JSON)', 'community'],
  ['multi_org', 'Additional organizations and teams', 'pro'],
  ['cost_reports', 'Cost reports', 'pro'],
  ['usage_all_orgs', 'Usage across all organizations', 'pro'],
  ['sso_oidc', 'SSO / OIDC', 'enterprise'],
  ['audit_logs', 'Audit logs', 'enterprise'],
  ['multi_instance', 'Multiple instances with Redis', 'enterprise'],
]

const RANK: Record<string, number> = { community: 0, pro: 1, enterprise: 2 }

/** A shortened server catalog as a license of the given plan sees it. */
export function licenseCatalog(plan: string, states: Record<string, string | undefined> = {}): LicenseFeature[] {
  return ENTRIES.map(([id, name, min]) => {
    const included = RANK[min] <= RANK[plan]
    return { id, name, plan: min, included, state: id in states ? states[id] : included ? 'active' : 'not_included' }
  })
}
