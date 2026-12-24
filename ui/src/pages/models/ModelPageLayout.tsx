import type { ReactNode } from 'react'
import { SectionedPage } from '../../components/layout/SectionedPage'
import type { SectionId } from './modelForm'

export { SaveBar } from '../../components/layout/SectionedPage'

const SECTIONS: { id: SectionId; label: string }[] = [
  { id: 'general', label: 'General' },
  { id: 'upstream', label: 'Upstream and access' },
  { id: 'deployments', label: 'Deployments and routing' },
  { id: 'limits', label: 'Limits and prices' },
  { id: 'privacy', label: 'Privacy' },
  { id: 'health', label: 'Health' },
]

export interface ModelPageLayoutProps {
  loadBalanced: boolean
  errors: Partial<Record<SectionId, number>>
  /** Raised by every save attempt that failed, to move to the first error. */
  jump: number
  header: ReactNode
  children: ReactNode
  footer?: ReactNode
}

export function ModelPageLayout({ loadBalanced, ...rest }: ModelPageLayoutProps) {
  return (
    <SectionedPage
      back={{ to: '/models', label: 'Models' }}
      navLabel="Model sections"
      sections={SECTIONS.filter((s) => loadBalanced || s.id !== 'deployments')}
      {...rest}
    />
  )
}
