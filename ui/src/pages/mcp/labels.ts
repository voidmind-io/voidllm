export function authBadgeVariant(authType: string): 'muted' | 'default' | 'info' {
  if (authType === 'none') return 'muted'
  if (authType === 'bearer') return 'default'
  return 'info'
}

export function authLabel(authType: string): string {
  if (authType === 'none') return 'None'
  if (authType === 'bearer') return 'Bearer'
  if (authType === 'header') return 'Header'
  if (authType === 'oauth') return 'OAuth'
  if (authType === 'oauth_user') return 'OAuth (each user)'
  return authType
}

export function scopeBadgeVariant(scope: string): 'default' | 'info' | 'success' | 'warning' {
  if (scope === 'global') return 'default'
  if (scope === 'org') return 'info'
  if (scope === 'user') return 'warning'
  return 'success'
}

export function scopeLabel(scope: string): string {
  if (scope === 'global') return 'Global'
  if (scope === 'org') return 'Organization'
  if (scope === 'team') return 'Team'
  if (scope === 'user') return 'Personal'
  return scope
}

export function sourceBadgeVariant(source: string): 'default' | 'muted' | 'warning' {
  if (source === 'yaml') return 'warning'
  if (source === 'builtin') return 'default'
  return 'muted'
}

export function sourceLabel(source: string): string {
  if (source === 'yaml') return 'YAML'
  if (source === 'builtin') return 'Built-in'
  return 'API'
}
