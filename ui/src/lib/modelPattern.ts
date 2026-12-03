export const PATTERN_PROVIDERS_BLOCKED: readonly string[] = ['bedrock', 'azure']

export const CONCRETE_MODEL_ID_RE = /^[A-Za-z0-9._:/@-]{1,128}$/

/** A model name is a pattern entry when it ends with a trailing asterisk. */
export function isPatternName(name: string): boolean {
  return name.endsWith('*')
}

/** The literal prefix of a pattern name (name without the trailing asterisk). */
export function patternPrefix(name: string): string {
  return isPatternName(name) ? name.slice(0, -1) : name
}

/** Returns an error message when the asterisk usage in a name is invalid, or null. */
export function validatePatternName(name: string): string | null {
  const count = name.split('*').length - 1
  if (count === 0) return null
  if (count > 1 || !name.endsWith('*')) {
    return "Only a single '*' is allowed, and only at the end of the name"
  }
  return null
}

/** Validates a concrete model id for a given pattern entry name, or returns null when valid. */
export function validateConcreteId(id: string, patternName: string): string | null {
  const prefix = patternPrefix(patternName)
  if (!id.startsWith(prefix)) return `Model id must start with '${prefix}'`
  if (!CONCRETE_MODEL_ID_RE.test(id)) {
    return 'Model id may contain letters, digits and . _ : / @ - (max 128 characters)'
  }
  return null
}
