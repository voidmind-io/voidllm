import { localId } from './localId'

// Helpers for Playground chat attachments. Attachments live in memory only and
// are never written to localStorage or sessionStorage.

export type AttachmentKind = 'image' | 'pdf'

export interface Attachment {
  id: string
  kind: AttachmentKind
  name: string
  mime: string
  dataUrl: string
  /** Size in bytes of the (possibly downscaled) payload that will be sent. */
  size: number
}

export type ContentPart =
  | { type: 'text'; text: string }
  | { type: 'image_url'; image_url: { url: string } }
  | { type: 'file'; file: { filename: string; file_data: string } }

export const ACCEPTED_ATTACHMENT_TYPES =
  'image/png,image/jpeg,image/gif,image/webp,application/pdf'
export const MAX_IMAGE_DIMENSION = 2048
export const JPEG_QUALITY = 0.9
export const MAX_GIF_BYTES = 5 * 1024 * 1024
export const MAX_RAW_IMAGE_BYTES = 20 * 1024 * 1024
export const MAX_PDF_BYTES = 10 * 1024 * 1024
export const MAX_ATTACHMENTS_PER_MESSAGE = 10
export const MAX_REQUEST_BYTES = 19 * 1024 * 1024
export const REQUEST_TOO_LARGE_MESSAGE =
  'Conversation too large: remove attachments or clear the chat'

const IMAGE_TYPES = ['image/png', 'image/jpeg', 'image/gif', 'image/webp']

/** Error whose message is safe to show directly to the user. */
export class AttachmentError extends Error {}

export function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

/** Reads a Blob as a base64 data URL. */
export function readAsDataURL(file: Blob): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => {
      if (typeof reader.result === 'string') resolve(reader.result)
      else reject(new Error('Unexpected file read result'))
    }
    reader.onerror = () => reject(new Error('Failed to read file'))
    reader.readAsDataURL(file)
  })
}

/** Approximate decoded byte size of a base64 data URL. */
export function dataUrlByteSize(dataUrl: string): number {
  const comma = dataUrl.indexOf(',')
  const b64 = comma >= 0 ? dataUrl.slice(comma + 1) : dataUrl
  const padding = b64.endsWith('==') ? 2 : b64.endsWith('=') ? 1 : 0
  return Math.max(0, Math.floor((b64.length * 3) / 4) - padding)
}

function loadImage(dataUrl: string): Promise<HTMLImageElement> {
  return new Promise((resolve, reject) => {
    const img = new Image()
    img.onload = () => resolve(img)
    img.onerror = () => reject(new Error('Failed to decode image'))
    img.src = dataUrl
  })
}

/**
 * Scales an image data URL so its longest side is at most MAX_IMAGE_DIMENSION.
 * PNG stays PNG, WebP stays WebP and JPEG stays JPEG (quality 0.9). Images that
 * already fit are returned unchanged.
 */
export async function downscaleImage(
  dataUrl: string,
  mime: string,
): Promise<{ dataUrl: string; mime: string }> {
  const img = await loadImage(dataUrl)
  const width = img.naturalWidth || img.width
  const height = img.naturalHeight || img.height
  const longest = Math.max(width, height)
  if (longest <= MAX_IMAGE_DIMENSION) return { dataUrl, mime }

  const scale = MAX_IMAGE_DIMENSION / longest
  const canvas = document.createElement('canvas')
  canvas.width = Math.max(1, Math.round(width * scale))
  canvas.height = Math.max(1, Math.round(height * scale))
  const ctx = canvas.getContext('2d')
  if (!ctx) throw new Error('Image processing is not available in this browser')
  ctx.drawImage(img, 0, 0, canvas.width, canvas.height)

  if (mime === 'image/png') {
    return { dataUrl: canvas.toDataURL('image/png'), mime: 'image/png' }
  }
  if (mime === 'image/webp') {
    const webp = canvas.toDataURL('image/webp', JPEG_QUALITY)
    if (webp.startsWith('data:image/webp')) return { dataUrl: webp, mime: 'image/webp' }
    // Browser cannot encode WebP and fell back to PNG.
    return { dataUrl: webp, mime: 'image/png' }
  }
  return { dataUrl: canvas.toDataURL('image/jpeg', JPEG_QUALITY), mime: 'image/jpeg' }
}

/** Synchronous pre-checks on type and size. Returns a user-facing message or null. */
export function checkFile(file: File): string | null {
  const name = file.name || 'attachment'
  if (file.type === 'application/pdf') {
    return file.size > MAX_PDF_BYTES
      ? `${name}: PDF is larger than ${formatBytes(MAX_PDF_BYTES)}`
      : null
  }
  if (!IMAGE_TYPES.includes(file.type)) {
    return `${name}: unsupported file type (use PNG, JPEG, GIF, WebP or PDF)`
  }
  if (file.type === 'image/gif') {
    return file.size > MAX_GIF_BYTES
      ? `${name}: GIF is larger than ${formatBytes(MAX_GIF_BYTES)}`
      : null
  }
  return file.size > MAX_RAW_IMAGE_BYTES
    ? `${name}: image is larger than ${formatBytes(MAX_RAW_IMAGE_BYTES)}`
    : null
}

/** Validates and converts a File into an Attachment. Throws AttachmentError. */
export async function prepareAttachment(file: File): Promise<Attachment> {
  const name = file.name || 'attachment'
  const id = localId()

  const problem = checkFile(file)
  if (problem) throw new AttachmentError(problem)

  if (file.type === 'application/pdf') {
    const dataUrl = await readAsDataURL(file)
    return { id, kind: 'pdf', name, mime: file.type, dataUrl, size: file.size }
  }

  const original = await readAsDataURL(file)

  if (file.type === 'image/gif') {
    // Re-encoding would drop the animation, so oversized GIFs are rejected.
    let img: HTMLImageElement
    try {
      img = await loadImage(original)
    } catch {
      throw new AttachmentError(`${name}: could not process image`)
    }
    const longest = Math.max(img.naturalWidth || img.width, img.naturalHeight || img.height)
    if (longest > MAX_IMAGE_DIMENSION) {
      throw new AttachmentError(`${name}: GIF is larger than ${MAX_IMAGE_DIMENSION}px`)
    }
    return { id, kind: 'image', name, mime: file.type, dataUrl: original, size: file.size }
  }

  let result: { dataUrl: string; mime: string }
  try {
    result = await downscaleImage(original, file.type)
  } catch {
    throw new AttachmentError(`${name}: could not process image`)
  }
  const size = result.dataUrl === original ? file.size : dataUrlByteSize(result.dataUrl)
  return { id, kind: 'image', name, mime: result.mime, dataUrl: result.dataUrl, size }
}

/** Builds message content: a plain string without attachments, else content parts. */
export function buildContent(text: string, attachments?: Attachment[]): string | ContentPart[] {
  if (!attachments || attachments.length === 0) return text
  const parts: ContentPart[] = []
  if (text) parts.push({ type: 'text', text })
  for (const a of attachments) {
    if (a.kind === 'image') {
      parts.push({ type: 'image_url', image_url: { url: a.dataUrl } })
    } else {
      parts.push({ type: 'file', file: { filename: a.name, file_data: a.dataUrl } })
    }
  }
  return parts
}

/** Byte length of the serialized JSON body. */
export function requestBodySize(serialized: string): number {
  return new Blob([serialized]).size
}
