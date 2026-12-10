import { Toggle } from '../ui/Toggle'
import { useUpdateOrg } from '../../hooks/useOrg'
import type { OrgResponse } from '../../hooks/useOrg'
import { useToast } from '../../hooks/useToast'

interface PersonalMCPServersToggleProps {
  org: OrgResponse
}

/** Org setting: whether members may add MCP servers only they can use. */
export function PersonalMCPServersToggle({ org }: PersonalMCPServersToggleProps) {
  const updateOrg = useUpdateOrg(org.id)
  const { toast } = useToast()
  const enabled = org.mcp_personal_servers_enabled !== false

  function handleChange(next: boolean) {
    updateOrg.mutate(
      { mcp_personal_servers_enabled: next },
      {
        onSuccess: () => {
          toast({
            variant: 'success',
            message: next ? 'Personal MCP servers enabled' : 'Personal MCP servers disabled',
          })
        },
        onError: (err) => {
          toast({
            variant: 'error',
            message: err instanceof Error ? err.message : 'Failed to save settings',
          })
        },
      },
    )
  }

  return (
    <div className="bg-bg-secondary rounded-xl border border-border p-6">
      <h3 className="text-[10px] font-medium tracking-widest uppercase text-text-tertiary mb-4">
        MCP Servers
      </h3>
      <div className="flex items-start justify-between gap-4">
        <div>
          <p className="text-sm text-text-primary">Members can add personal MCP servers</p>
          <p className="text-xs text-text-tertiary mt-1">
            A personal server is visible and usable only by the member who added it. Turning this
            off stops new personal servers; existing ones keep working.
          </p>
        </div>
        <Toggle
          aria-label="Members can add personal MCP servers"
          checked={enabled}
          onChange={handleChange}
          disabled={updateOrg.isPending}
        />
      </div>
    </div>
  )
}
