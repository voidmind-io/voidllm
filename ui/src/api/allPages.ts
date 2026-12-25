import { IncompleteListError } from '../lib/incompleteList'
import apiClient from './client'

/** The most entries the server gives in one page. */
const PAGE_SIZE = 100
/** Upper bound of pages read, so a broken cursor cannot loop forever. */
const MAX_PAGES = 20

interface Page<T> {
  data: T[]
  has_more: boolean
  next_cursor?: string
}

export interface AllPagesOptions {
  /** Query parameters sent with every page, besides limit and cursor. */
  params?: Record<string, string>
  /**
   * Returns what was read when a later page fails or the page bound is
   * reached. Only for lookups that say so where an entry is missing.
   */
  keepPartial?: boolean
}

/**
 * Reads a paginated list page by page. It fails when the list cannot be read
 * to its end, so that a part of it is never taken for the whole.
 */
export async function fetchAllPages<T>(
  path: string,
  signal: AbortSignal,
  { params, keepPartial = false }: AllPagesOptions = {},
): Promise<T[]> {
  const entries: T[] = []
  let cursor = ''
  for (let page = 0; page < MAX_PAGES; page++) {
    const query = new URLSearchParams({ ...params, limit: String(PAGE_SIZE) })
    if (cursor) query.set('cursor', cursor)
    let res: Page<T>
    try {
      res = await apiClient<Page<T>>(`${path}?${query}`, { signal })
    } catch (err) {
      if (!keepPartial || page === 0 || signal.aborted) throw err
      return entries
    }
    entries.push(...res.data)
    if (!res.has_more) return entries
    if (!res.next_cursor) break
    cursor = res.next_cursor
  }
  if (keepPartial) return entries
  throw new IncompleteListError(`The list is incomplete: only ${entries.length} entries could be read`)
}
