import { describe, expect, it } from 'vitest'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'

// Read the real CSS source so the WCAG checks run against the shipped tokens.
// Tests run with the UI package as their working directory.
const css = readFileSync(resolve(process.cwd(), 'src/styles/globals.css'), 'utf8')

function block(selector: string): string {
  const start = css.indexOf(selector)
  if (start === -1) throw new Error(`selector not found: ${selector}`)
  const open = css.indexOf('{', start)
  let depth = 0
  for (let i = open; i < css.length; i++) {
    if (css[i] === '{') depth++
    if (css[i] === '}') {
      depth--
      if (depth === 0) return css.slice(open + 1, i)
    }
  }
  throw new Error(`unterminated block: ${selector}`)
}

function token(body: string, name: string): string {
  const match = new RegExp(`${name}:\\s*([^;]+);`).exec(body)
  if (!match) throw new Error(`token not found: ${name}`)
  return match[1].trim()
}

function luminance(hex: string): number {
  const value = hex.replace('#', '')
  const channels = [0, 2, 4].map((i) => parseInt(value.slice(i, i + 2), 16) / 255)
  const linear = channels.map((c) => (c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4))
  return 0.2126 * linear[0] + 0.7152 * linear[1] + 0.0722 * linear[2]
}

function contrast(a: string, b: string): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x)
  return (hi + 0.05) / (lo + 0.05)
}

describe('light theme tokens', () => {
  const light = block(":root[data-theme='light']")
  const white = token(light, '--color-bg-primary')
  const secondary = token(light, '--color-bg-secondary')

  it('defines the light palette from the plan', () => {
    expect(white).toBe('#ffffff')
    expect(token(light, '--color-bg-secondary')).toBe('#f8fafc')
    expect(token(light, '--color-bg-tertiary')).toBe('#f1f5f9')
    expect(token(light, '--color-text-primary')).toBe('#0f172a')
    expect(token(light, '--color-text-secondary')).toBe('#475569')
    expect(token(light, '--color-accent')).toBe('#7c3aed')
    expect(token(light, '--color-success')).toBe('#15803d')
    expect(token(light, '--color-warning')).toBe('#b45309')
    expect(token(light, '--color-error')).toBe('#b91c1c')
    expect(token(light, '--color-info')).toBe('#1d4ed8')
    expect(token(light, '--color-border')).toBe('#e2e8f0')
    expect(token(light, '--gradient-start')).toBe('#4f46e5')
    expect(token(light, '--gradient-mid')).toBe('#7c3aed')
    expect(token(light, '--gradient-end')).toBe('#9333ea')
  })

  it('meets WCAG AA for text and status colors on primary and secondary backgrounds', () => {
    const names = [
      '--color-text-primary',
      '--color-text-secondary',
      '--color-text-tertiary',
      '--color-accent',
      '--color-success',
      '--color-warning',
      '--color-error',
      '--color-info',
    ]
    for (const bg of [white, secondary]) {
      for (const name of names) {
        expect(contrast(token(light, name), bg), `${name} on ${bg}`).toBeGreaterThanOrEqual(4.5)
      }
    }
  })

  it('keeps the default dark block and print override', () => {
    const dark = block('@theme')
    expect(token(dark, '--color-bg-primary')).toBe('#0a0a0f')
    expect(css).toContain(':root:has(.print-report)')
    expect(css).toMatch(/:root\s*\{\s*color-scheme:\s*dark;/)
  })
})
