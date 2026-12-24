import { Button } from '../../components/ui/Button'
import type { ProviderKey } from '../../lib/providers'
import { DeploymentFields } from './DeploymentFields'
import { validateDeployment } from './deploymentForm'
import { newDraft, type Drafts, type OpenDraft } from './draftDeployments'
import { IconPencil, IconTrash } from './icons'
import { providerLabels } from './options'

export interface DraftDeploymentsProps {
  drafts: Drafts
  onChange: (drafts: Drafts) => void
  disabled?: boolean
  error?: string
  /** Point out cards without an API key, for a copy whose keys were not carried over. */
  markMissingKeys?: boolean
}

export function DraftDeployments({ drafts, onChange, disabled, error, markMissingKeys }: DraftDeploymentsProps) {
  const { list, open } = drafts

  function save(card: OpenDraft) {
    const errors = validateDeployment(card.values)
    if (Object.keys(errors).length > 0) {
      onChange({ list, open: { ...card, errors } })
      return
    }
    const next =
      card.index === null ? [...list, card.values] : list.map((d, i) => (i === card.index ? card.values : d))
    onChange({ list: next, open: null })
  }

  function remove(index: number) {
    let nextOpen = open
    if (open?.index === index) nextOpen = null
    else if (open?.index != null && open.index > index) nextOpen = { ...open, index: open.index - 1 }
    onChange({ list: list.filter((_, i) => i !== index), open: nextOpen })
  }

  const card = (current: OpenDraft) => {
    const title = current.index === null ? 'New Deployment' : 'Edit Deployment'
    return (
      <div role="group" aria-label={title} className="space-y-3 rounded-md border border-accent/40 bg-bg-tertiary/50 p-3">
        <p className="text-xs font-medium text-text-tertiary uppercase tracking-wider">{title}</p>
        <DeploymentFields
          values={current.values}
          onChange={(values) => onChange({ list, open: { ...current, values } })}
          errors={current.errors}
          disabled={disabled}
        />
        <div className="flex gap-2">
          <Button size="sm" onClick={() => save(current)} disabled={disabled}>
            {current.index === null ? 'Add' : 'Save'}
          </Button>
          <Button size="sm" variant="secondary" onClick={() => onChange({ list, open: null })} disabled={disabled}>
            Cancel
          </Button>
        </div>
      </div>
    )
  }

  return (
    <div className="space-y-2">
      <span className="block text-sm font-medium text-text-secondary">Deployments</span>
      {list.length === 0 && !open && <p className="text-sm text-text-tertiary">No deployments added yet.</p>}
      {list.map((dep, index) => (
        <div key={index}>
          {open?.index === index ? (
            card(open)
          ) : (
            <div className="flex items-center justify-between gap-2 rounded-md border border-border px-3 py-2">
              <div className="min-w-0 truncate">
                <span className="font-mono text-sm text-text-primary">{dep.name}</span>
                <span className="text-text-tertiary text-xs ml-2">
                  {providerLabels[dep.provider as ProviderKey] ?? dep.provider}
                </span>
                <span className="text-text-tertiary text-xs ml-2 hidden sm:inline">{dep.baseUrl}</span>
                {markMissingKeys && !dep.apiKey && !(dep.provider === 'bedrock' && dep.bedrockAuth === 'iam') && (
                  <span className="text-warning text-xs ml-2">no API key</span>
                )}
              </div>
              <div className="flex items-center gap-1 shrink-0">
                <button
                  type="button"
                  onClick={() =>
                    onChange({ list, open: { index, values: { ...dep }, initial: { ...dep }, errors: {} } })
                  }
                  disabled={disabled || open !== null}
                  className="p-1.5 rounded text-text-tertiary hover:text-text-primary hover:bg-bg-tertiary transition-colors disabled:opacity-50 disabled:pointer-events-none"
                  title="Edit deployment"
                  aria-label="Edit deployment"
                >
                  <IconPencil />
                </button>
                <button
                  type="button"
                  onClick={() => remove(index)}
                  disabled={disabled}
                  className="p-1.5 rounded text-text-tertiary hover:text-error hover:bg-error/10 transition-colors disabled:opacity-50 disabled:pointer-events-none"
                  title="Remove deployment"
                  aria-label="Remove deployment"
                >
                  <IconTrash />
                </button>
              </div>
            </div>
          )}
        </div>
      ))}
      {open && list.length > (open.index === null ? 0 : 1) && (
        <p className="text-xs text-text-tertiary">Add, save or cancel the open deployment to edit another one.</p>
      )}
      {error && (
        <p role="alert" tabIndex={-1} data-invalid className="text-xs text-error">
          {error}
        </p>
      )}
      {open && open.index === null && card(open)}
      {!open && (
        <button
          type="button"
          onClick={() => onChange({ list, open: newDraft() })}
          disabled={disabled}
          className="text-xs text-accent hover:text-accent/80 transition-colors py-1 disabled:opacity-50"
        >
          + Add Deployment
        </button>
      )}
    </div>
  )
}
