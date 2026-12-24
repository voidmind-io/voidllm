let last = 0

/**
 * Returns an id that is unique within this page load, for list keys that never
 * leave the browser. Not random: do not use it where an id must be unguessable.
 * (crypto.randomUUID is missing when the UI is served over plain HTTP.)
 */
export function localId(): string {
  last += 1
  return `local-${last}`
}
