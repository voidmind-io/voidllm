import { fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { pushLayer } from '../../lib/overlay'
import { ReasonTooltip } from './ReasonTooltip'

function setup() {
  render(
    <ReasonTooltip reason="Not now">
      {(describedBy) => (
        <button type="button" aria-disabled="true" aria-describedby={describedBy}>
          Delete
        </button>
      )}
    </ReasonTooltip>,
  )
  return { button: screen.getByRole('button', { name: 'Delete' }), tip: screen.getByText('Not now') }
}

describe('ReasonTooltip', () => {
  it('describes the control before it is shown', () => {
    const { button, tip } = setup()
    expect(button).toHaveAccessibleDescription('Not now')
    expect(tip).toHaveClass('invisible')
  })

  it('shows on keyboard focus and hides on Escape and blur', async () => {
    const { button, tip } = setup()
    await userEvent.tab()
    expect(button).toHaveFocus()
    expect(tip).toHaveClass('visible')
    await userEvent.keyboard('{Escape}')
    expect(tip).toHaveClass('invisible')
    await userEvent.keyboard('{Enter}')
    expect(tip).toHaveClass('visible')
    await userEvent.tab()
    expect(tip).toHaveClass('invisible')
  })

  it('shows on hover and stays while the pointer is on the text', async () => {
    const { button, tip } = setup()
    await userEvent.hover(button)
    expect(tip).toHaveClass('visible')
    await userEvent.hover(tip)
    expect(tip).toHaveClass('visible')
    await userEvent.unhover(tip)
    expect(tip).toHaveClass('invisible')
  })

  it('stays while the button has focus when the pointer leaves', async () => {
    const { button, tip } = setup()
    await userEvent.tab()
    await userEvent.hover(button)
    await userEvent.unhover(button)
    expect(tip).toHaveClass('visible')
  })

  it('stays while the pointer is on it when the button loses focus', async () => {
    const { button, tip } = setup()
    await userEvent.tab()
    await userEvent.hover(button)
    await userEvent.tab()
    expect(button).not.toHaveFocus()
    expect(tip).toHaveClass('visible')
  })

  it('closes on a tap outside, which need not move the focus', async () => {
    const { button, tip } = setup()
    await userEvent.click(button)
    fireEvent.pointerDown(tip)
    expect(tip).toHaveClass('visible')
    fireEvent.pointerDown(document.body)
    expect(tip).toHaveClass('invisible')
  })

  it('leaves an Escape alone that a layer above has handled', async () => {
    const { tip } = setup()
    await userEvent.tab()
    const onEscape = vi.fn()
    const release = pushLayer({ onEscape })
    try {
      await userEvent.keyboard('{Escape}')
      expect(onEscape).toHaveBeenCalledOnce()
      expect(tip).toHaveClass('visible')
    } finally {
      release()
    }
    await userEvent.keyboard('{Escape}')
    expect(tip).toHaveClass('invisible')
  })
})
