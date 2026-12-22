import { Outlet } from 'react-router-dom'
import { PageHeader } from '../components/ui/PageHeader'
import { Tabs } from '../components/ui/Tabs'
import { useMe } from '../hooks/useMe'
import type { Tab } from '../components/ui/Tabs'
import { isOrgAdmin as hasOrgAdminRole } from '../lib/roles'

export default function OrganizationPage() {
  const { data: me } = useMe()

  const isOrgAdmin = hasOrgAdminRole(me)

  const tabs: Tab[] = [
    ...(isOrgAdmin
      ? [
          { label: 'Members', path: '/org/users' },
          { label: 'Models', path: '/org/models' },
          { label: 'MCP Servers', path: '/org/mcp-access' },
          { label: 'Alerts', path: '/org/alerts' },
          { label: 'Privacy', path: '/org/privacy' },
        ]
      : []),
    { label: 'Settings', path: '/org/settings' },
  ]

  return (
    <>
      <PageHeader title="Organization" description="Manage your organization" />
      <Tabs tabs={tabs} />
      <Outlet />
    </>
  )
}
