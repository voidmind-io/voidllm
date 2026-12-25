import { Banner } from '../../components/ui/Banner'
import { Button } from '../../components/ui/Button'
import { Toggle } from '../../components/ui/Toggle'

interface RemoveKeyOptionProps {
  checked: boolean
  onChange: (checked: boolean) => void
  disabled?: boolean
}

/** The choice to remove the stored key when the provider or address changes. */
export function RemoveKeyOption({ checked, onChange, disabled }: RemoveKeyOptionProps) {
  return (
    <div>
      <Toggle size="sm" label="Save without a key" checked={checked} onChange={onChange} disabled={disabled} />
      <p className="mt-1 text-xs text-text-tertiary">Removes the stored key.</p>
    </div>
  )
}

/** Shown after the server refused a save because the entry had changed. */
export function ChangedMeanwhile({ onReload, className }: { onReload: () => void; className?: string }) {
  return (
    <div className={className}>
      <Banner
        variant="warning"
        title="This entry was changed meanwhile."
        description="Reload it and save again. Your input is kept."
      />
      <Button variant="secondary" size="sm" className="mt-2" onClick={onReload}>
        Reload
      </Button>
    </div>
  )
}
