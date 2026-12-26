import { render } from '@testing-library/react'
import { describe, it, expect } from 'vitest'
import { CostIcon } from './CostIcon'

describe('CostIcon', () => {
  it('is decorative and takes svg props', () => {
    const { container } = render(<CostIcon width="16" className="h-5" />)
    const svg = container.querySelector('svg')
    expect(svg).toHaveAttribute('aria-hidden', 'true')
    expect(svg).toHaveAttribute('width', '16')
    expect(svg).toHaveClass('h-5')
  })
})
