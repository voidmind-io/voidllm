import { afterEach, beforeEach, describe, expect, it, vi, onTestFinished } from 'vitest'
import {
  AttachmentError,
  buildContent,
  dataUrlByteSize,
  downscaleImage,
  prepareAttachment,
  readAsDataURL,
  requestBodySize,
} from './attachments'
import type { Attachment } from './attachments'

let imageSize = { width: 100, height: 100 }

class FakeImage {
  onload: (() => void) | null = null
  onerror: (() => void) | null = null
  naturalWidth = 0
  naturalHeight = 0
  width = 0
  height = 0
  set src(_v: string) {
    this.naturalWidth = imageSize.width
    this.naturalHeight = imageSize.height
    queueMicrotask(() => this.onload?.())
  }
}

const drawImage = vi.fn()
const toDataURL = vi.fn((type: string) => `data:${type};base64,AAAA`)

beforeEach(() => {
  imageSize = { width: 100, height: 100 }
  vi.stubGlobal('Image', FakeImage)
  drawImage.mockClear()
  toDataURL.mockClear()
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockImplementation(
    (() => ({ drawImage })) as unknown as typeof HTMLCanvasElement.prototype.getContext,
  )
  vi.spyOn(HTMLCanvasElement.prototype, 'toDataURL').mockImplementation(
    toDataURL as unknown as typeof HTMLCanvasElement.prototype.toDataURL,
  )
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('readAsDataURL', () => {
  it('returns a base64 data URL', async () => {
    const url = await readAsDataURL(new Blob(['hi'], { type: 'text/plain' }))
    expect(url).toBe('data:text/plain;base64,aGk=')
  })
})

describe('dataUrlByteSize', () => {
  it('computes decoded size', () => {
    expect(dataUrlByteSize('data:text/plain;base64,aGk=')).toBe(2)
  })
})

describe('downscaleImage', () => {
  it('keeps small images unchanged', async () => {
    const r = await downscaleImage('data:image/png;base64,QQ==', 'image/png')
    expect(r.dataUrl).toBe('data:image/png;base64,QQ==')
    expect(toDataURL).not.toHaveBeenCalled()
  })

  it('downscales large PNG to 2048 and keeps PNG', async () => {
    imageSize = { width: 4096, height: 1024 }
    const r = await downscaleImage('data:image/png;base64,QQ==', 'image/png')
    expect(drawImage).toHaveBeenCalledWith(expect.anything(), 0, 0, 2048, 512)
    expect(r.mime).toBe('image/png')
    expect(toDataURL).toHaveBeenCalledWith('image/png')
  })

  it('keeps large WebP as WebP quality 0.9', async () => {
    imageSize = { width: 1000, height: 3000 }
    const r = await downscaleImage('data:image/webp;base64,QQ==', 'image/webp')
    expect(r.mime).toBe('image/webp')
    expect(toDataURL).toHaveBeenCalledWith('image/webp', 0.9)
  })

  it('falls back to PNG when the browser cannot encode WebP', async () => {
    imageSize = { width: 1000, height: 3000 }
    toDataURL.mockImplementationOnce(() => 'data:image/png;base64,AAAA')
    const r = await downscaleImage('data:image/webp;base64,QQ==', 'image/webp')
    expect(r.mime).toBe('image/png')
  })

  it('keeps large JPEG as JPEG', async () => {
    imageSize = { width: 3000, height: 1000 }
    const r = await downscaleImage('data:image/jpeg;base64,QQ==', 'image/jpeg')
    expect(r.mime).toBe('image/jpeg')
    expect(toDataURL).toHaveBeenCalledWith('image/jpeg', 0.9)
  })
})

describe('prepareAttachment', () => {
  it('rejects PDFs over 10 MB', async () => {
    const file = new File([new Uint8Array(10 * 1024 * 1024 + 1)], 'big.pdf', {
      type: 'application/pdf',
    })
    await expect(prepareAttachment(file)).rejects.toBeInstanceOf(AttachmentError)
  })

  it('rejects GIFs over 5 MB and keeps small GIFs', async () => {
    const big = new File([new Uint8Array(5 * 1024 * 1024 + 1)], 'a.gif', { type: 'image/gif' })
    await expect(prepareAttachment(big)).rejects.toThrow(/GIF/)
    const small = new File(['GIF89a'], 'b.gif', { type: 'image/gif' })
    const a = await prepareAttachment(small)
    expect(a.kind).toBe('image')
    expect(a.mime).toBe('image/gif')
    expect(a.dataUrl.startsWith('data:image/gif;base64,')).toBe(true)
  })

  it('rejects non-GIF images above 20 MB before decoding', async () => {
    const big = new File([new Uint8Array(20 * 1024 * 1024 + 1)], 'huge.png', { type: 'image/png' })
    await expect(prepareAttachment(big)).rejects.toThrow(/larger than 20\.0 MB/)
  })

  it('rejects GIFs wider than 2048 px', async () => {
    imageSize = { width: 2049, height: 10 }
    await expect(
      prepareAttachment(new File(['GIF89a'], 'w.gif', { type: 'image/gif' })),
    ).rejects.toThrow(/2048px/)
  })

  it('rejects unsupported types', async () => {
    await expect(prepareAttachment(new File(['x'], 'a.txt', { type: 'text/plain' }))).rejects.toThrow(
      /unsupported/,
    )
  })

  it('accepts a PDF', async () => {
    const a = await prepareAttachment(new File(['%PDF'], 'doc.pdf', { type: 'application/pdf' }))
    expect(a.kind).toBe('pdf')
    expect(a.name).toBe('doc.pdf')
  })
})

describe('buildContent', () => {
  const img: Attachment = { id: '1', kind: 'image', name: 'a.png', mime: 'image/png', dataUrl: 'data:image/png;base64,AA==', size: 1 }
  const pdf: Attachment = { id: '2', kind: 'pdf', name: 'd.pdf', mime: 'application/pdf', dataUrl: 'data:application/pdf;base64,AA==', size: 1 }

  it('returns a string without attachments', () => {
    expect(buildContent('hi')).toBe('hi')
    expect(buildContent('hi', [])).toBe('hi')
  })

  it('puts text first then parts', () => {
    expect(buildContent('hi', [img, pdf])).toEqual([
      { type: 'text', text: 'hi' },
      { type: 'image_url', image_url: { url: img.dataUrl } },
      { type: 'file', file: { filename: 'd.pdf', file_data: pdf.dataUrl } },
    ])
  })

  it('omits empty text', () => {
    expect(buildContent('', [img])).toEqual([{ type: 'image_url', image_url: { url: img.dataUrl } }])
  })
})

describe('requestBodySize', () => {
  it('counts bytes, not characters', () => {
    expect(requestBodySize('aé')).toBe(3)
  })
})

describe('prepareAttachment without crypto.randomUUID (plain HTTP)', () => {
  it('gives every attachment its own id', async () => {
    vi.stubGlobal('crypto', {})
    onTestFinished(() => void vi.unstubAllGlobals())
    const pdf = () => new File(['%PDF-1.4'], 'doc.pdf', { type: 'application/pdf' })
    const first = await prepareAttachment(pdf())
    const second = await prepareAttachment(pdf())
    expect(first.id).not.toBe(second.id)
  })
})
