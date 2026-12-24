/** A labelled value of a key that cannot be edited. */
export function ReadOnlyValue({ label, value, title }: { label: string; value: string; title?: string }) {
  return (
    <div>
      <p className="mb-1.5 text-xs font-medium text-text-secondary">{label}</p>
      <div title={title} className="break-all rounded-md border border-border bg-bg-tertiary px-3 py-2 text-sm text-text-primary">
        {value}
      </div>
    </div>
  )
}
