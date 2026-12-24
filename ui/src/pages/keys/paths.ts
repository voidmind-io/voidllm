export function keyPath(id: string): string {
  return `/keys/${encodeURIComponent(id)}`
}
