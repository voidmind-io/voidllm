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

  it('leaves nothing behind when the setup throws', async () => {
    stubCopyCommand()
    vi.spyOn(document, 'addEventListener').mockImplementationOnce(() => {
      throw new Error('setup failed')
    })
    await expect(copyText('vl_uk_secret')).rejects.toThrow()
    expect(document.body).toBeEmptyDOMElement()
  })

  it('does not report an empty string as copied', async () => {
    const command = stubCopyCommand()
    await expect(copyText('')).rejects.toThrow()
    expect(command.copied).toEqual([])
  })
})

describe('copyText when navigator.clipboard refuses (HTTPS)', () => {
  const writeText = vi.fn(() => Promise.reject(new Error('NotAllowedError')))
  beforeEach(() => vi.stubGlobal('navigator', { clipboard: { writeText } }))
  afterEach(() => vi.unstubAllGlobals())

  it('falls back to the copy command', async () => {
    const command = stubCopyCommand()
    await copyText('vl_uk_abc')
    expect(writeText).toHaveBeenCalledWith('vl_uk_abc')
    expect(command.copied).toEqual(['vl_uk_abc'])
  })

  it('rejects when the command is refused too', async () => {
    stubCopyCommand(false)
    await expect(copyText('vl_uk_abc')).rejects.toThrow()
  })
})
