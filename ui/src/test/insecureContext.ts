import { onTestFinished } from 'vitest'

/**
 * jsdom has no document.execCommand. This stands in for the copy command: it
 * fires a copy event and records what the page put on the clipboard. With
 * allowed=false it refuses, as a browser does outside a user action.
 */
export function stubCopyCommand(allowed = true): { copied: string[] } {
  const result = { copied: [] as string[] }
  document.execCommand = (command: string) => {
    if (command !== 'copy' || !allowed) return false
    const event = new Event('copy', { cancelable: true })
    Object.assign(event, {
      clipboardData: { setData: (_type: string, value: string) => result.copied.push(value) },
    })
    document.dispatchEvent(event)
    return true
  }
  onTestFinished(() => {
    Reflect.deleteProperty(document, 'execCommand')
  })
  return result
}
