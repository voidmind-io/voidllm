import type { ReactNode } from 'react'
import { cn } from '../../lib/utils'

export interface CardProps {
  children: ReactNode
  className?: string
}

/** Panel on the page background that stacks its content. */
export function Card({ children, className }: CardProps) {
  return (
    <div className={cn('bg-bg-secondary rounded-xl border border-border p-6 space-y-4', className)}>
      {children}
    </div>
  )
}

export interface SectionProps extends CardProps {
  title: string
}

/** A Card with a small uppercase heading. */
export function Section({ title, children, className }: SectionProps) {
  return (
    <Card className={className}>
      <h3 className="text-[10px] font-medium tracking-widest uppercase text-text-tertiary mb-4">
        {title}
      </h3>
      {children}
    </Card>
  )
}
