import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { copyText } from './clipboard'
import { stubCopyCommand } from '../test/insecureContext'

describe('copyText without navigator.clipboard (plain HTTP)', () => {
  beforeEach(() => vi.stubGlobal('navigator', {}))
  afterEach(() => vi.unstubAllGlobals())

  it('copies the exact text through the copy command', async () => {
    const command = stubCopyCommand()
    await copyText('vl_uk_abc\nsecond line')
    expect(command.copied).toEqual(['vl_uk_abc\nsecond line'])
    expect(document.body).toBeEmptyDOMElement()
  })

  it('rejects when the command is refused', async () => {
    stubCopyCommand(false)
    await expect(copyText('x')).rejects.toThrow()
    expect(document.body).toBeEmptyDOMElement()
  })

  it('rejects when the command does not exist', async () => {
    await expect(copyText('x')).rejects.toThrow()
    expect(document.body).toBeEmptyDOMElement()
  })
})
