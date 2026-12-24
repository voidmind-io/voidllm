import { useState } from 'react'
import { CODE_MODE_OFF_MESSAGE, useCodeModeState } from '../../hooks/useMCPServers'
import type { MCPServerResponse } from '../../hooks/useMCPServers'
import { useToast } from '../../hooks/useToast'
import { cn } from '../../lib/utils'
import { IconChevronDown, IconCopy } from './icons'

interface ClientConfigSnippetProps {
  label: string | null
  config: string
  onCopy: () => void
}

function ClientConfigSnippet({ label, config, onCopy }: ClientConfigSnippetProps) {
  function handleCopy() {
    navigator.clipboard.writeText(config).then(onCopy).catch(() => {
      /* clipboard unavailable, fail silently */
    })
  }

  return (
    <div className="space-y-1">
      {label !== null && (
        <span className="text-xs text-text-tertiary">{label}</span>
      )}
      <div className="relative group">
        <pre className="bg-bg-tertiary rounded-md px-3 py-2.5 text-xs font-mono text-text-secondary overflow-x-auto leading-relaxed whitespace-pre">
          {config}
        </pre>
        <button
          type="button"
          onClick={handleCopy}
          className="absolute top-2 right-2 p-1.5 rounded-md text-text-tertiary hover:text-text-primary hover:bg-bg-primary/60 transition-colors opacity-0 group-hover:opacity-100 focus:opacity-100"
          aria-label="Copy config to clipboard"
        >
          <IconCopy />
        </button>
      </div>
    </div>
  )
}

function getBaseUrl(): string {
  const origin = window.location.origin
  if (origin.includes('localhost') || origin.includes('127.0.0.1')) {
    return 'https://your-voidllm-domain'
  }
  return origin
}

type MCPConfigFormat = 'claude-code' | 'cursor'

function generateMCPConfig(alias: string, isCodeMode: boolean, format: MCPConfigFormat): string {
  const base = getBaseUrl()
  const name = isCodeMode ? 'voidllm-code' : alias
  const url = isCodeMode ? `${base}/api/v1/mcp` : `${base}/api/v1/mcp/${alias}`
  const headers = { Authorization: 'Bearer <your-api-key>' }
  const entry = format === 'claude-code' ? { type: 'http', url, headers } : { url, headers }
  return JSON.stringify({ mcpServers: { [name]: entry } }, null, 2)
}

/** Collapsible client configuration of one server, with copy buttons. */
export function ClientConfig({ server }: { server: MCPServerResponse }) {
  const [configOpen, setConfigOpen] = useState(false)
  const [configFormat, setConfigFormat] = useState<MCPConfigFormat>('claude-code')
  const codeModeState = useCodeModeState()
  const codeModeOff = codeModeState === 'off'
  const { toast } = useToast()

  function handleCopyConfig(isCodeMode?: boolean) {
    const config = generateMCPConfig(server.alias, isCodeMode === true, configFormat)
    navigator.clipboard.writeText(config).then(() => {
      toast({ variant: 'success', message: 'Copied to clipboard' })
    }).catch(() => {})
  }

  return (
    <div>
      <div className="flex items-center justify-between">
        <button
          type="button"
          onClick={() => setConfigOpen(!configOpen)}
          className="inline-flex items-center gap-1.5 text-xs font-medium uppercase tracking-wider text-text-tertiary hover:text-text-secondary transition-colors"
        >
          <span className={cn('transition-transform', configOpen && 'rotate-180')}>
            <IconChevronDown />
          </span>
          Client Config
        </button>
        <div className="flex items-center gap-1">
          <div role="tablist" aria-label="Client config format" className="inline-flex rounded-md border border-border p-0.5 mr-1">
            {([['claude-code', 'Claude Code'], ['cursor', 'Cursor']] as const).map(([value, text]) => (
              <button
                key={value}
                type="button"
                role="tab"
                aria-selected={configFormat === value}
                onClick={() => setConfigFormat(value)}
                className={cn(
                  'px-2 py-0.5 rounded text-xs transition-colors',
                  configFormat === value
                    ? 'bg-bg-tertiary text-text-primary'
                    : 'text-text-tertiary hover:text-text-secondary',
                )}
              >
                {text}
              </button>
            ))}
          </div>
          {server.alias === 'voidllm' && codeModeState === 'on' && (
            <button
              type="button"
              onClick={() => handleCopyConfig(true)}
              className="inline-flex items-center gap-1 px-2 py-1 rounded-md text-xs text-text-tertiary hover:text-text-primary hover:bg-bg-tertiary transition-colors"
              title="Copy Code Mode config"
            >
              <IconCopy />
              Code Mode
            </button>
          )}
          <button
            type="button"
            onClick={() => handleCopyConfig()}
            className="inline-flex items-center gap-1 px-2 py-1 rounded-md text-xs text-text-tertiary hover:text-text-primary hover:bg-bg-tertiary transition-colors"
            title="Copy config to clipboard"
          >
            <IconCopy />
            Copy
          </button>
        </div>
      </div>
      {configOpen && (
        <div className="mt-2 space-y-2">
          <ClientConfigSnippet
            label={null}
            config={generateMCPConfig(server.alias, false, configFormat)}
            onCopy={() => toast({ variant: 'success', message: 'Copied to clipboard' })}
          />
          {server.alias === 'voidllm' && codeModeState === 'on' && (
            <ClientConfigSnippet
              label="Code Mode (all tools)"
              config={generateMCPConfig(server.alias, true, configFormat)}
              onCopy={() => toast({ variant: 'success', message: 'Copied to clipboard' })}
            />
          )}
          {server.alias === 'voidllm' && codeModeOff && (
            <p className="text-xs text-text-tertiary">Code Mode config unavailable. {CODE_MODE_OFF_MESSAGE}</p>
          )}
        </div>
      )}
    </div>
  )
}
