import { Outlet } from 'react-router-dom'
import { useMe } from '../../hooks/useMe'
import type { MeResponse } from '../../hooks/useMe'
import { isOrgAdmin } from '../../lib/roles'
import { LoadError } from '../features/privacy/LoadError'
import { PageHeader } from '../ui/PageHeader'

const allowed = {
  org_admin: isOrgAdmin,
  system_admin: (me: MeResponse) => me.is_system_admin,
}

export interface RequireRoleProps {
  min: keyof typeof allowed
  /** Page header shown while the role loads and when access is denied. */
  title: string
  description: string
  deniedMessage: string
}

/**
 * Layout route that renders its child routes only once the caller is known to
 * have the role, so that they send no request before. UX only, the backend
 * enforces roles.
 */
export function RequireRole({ min, title, description, deniedMessage }: RequireRoleProps) {
  const { data: me, isError, refetch } = useMe()

  if (me && allowed[min](me)) return <Outlet />

  return (
    <>
      <PageHeader title={title} description={description} />
      {me ? (
        <div className="rounded-lg border border-border bg-bg-secondary p-12 text-center">
          <p className="text-sm text-text-tertiary">{deniedMessage}</p>
        </div>
      ) : isError ? (
        <LoadError message="Failed to load your account." onRetry={() => void refetch()} />
      ) : (
        <div aria-label="Loading" className="h-48 animate-pulse rounded-xl bg-bg-tertiary" />
      )}
    </>
  )
}
