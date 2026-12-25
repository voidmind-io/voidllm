// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import type { ReactNode } from 'react'

export interface SectionProps {
  title: string
  description?: string
  children: ReactNode
}

export function Section({ title, description, children }: SectionProps) {
  return (
    <section aria-label={title} className="space-y-4 rounded-xl border border-border bg-bg-secondary p-6">
      <div>
        <h3 className="text-sm font-semibold text-text-primary">{title}</h3>
        {description !== undefined && <p className="mt-1 text-xs text-text-tertiary">{description}</p>}
      </div>
      {children}
    </section>
  )
}
