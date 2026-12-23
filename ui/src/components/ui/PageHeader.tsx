export interface PageHeaderProps {
  title: string
  description?: string
  actions?: React.ReactNode
}

export function PageHeader({ title, description, actions }: PageHeaderProps) {
  return (
    <div className="mb-6 flex items-start justify-between max-lg:flex-wrap max-lg:gap-3">
      <div className="min-w-0 max-lg:[overflow-wrap:anywhere]">
        <h1 className="text-2xl font-bold text-text-primary">{title}</h1>
        {description && (
          <p className="mt-1 text-sm text-text-secondary">{description}</p>
        )}
      </div>
      {actions && <div className="flex items-center gap-3 max-lg:flex-wrap">{actions}</div>}
    </div>
  )
}
