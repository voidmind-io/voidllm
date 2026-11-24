import { describe, it, expect } from 'vitest'
import { parseMoneyInput, formatMoney, costLimitToInput, decimalEquals, normalizeDecimal } from './utils'

describe('parseMoneyInput', () => {
  it('treats empty and whitespace as unlimited', () => {
    expect(parseMoneyInput('')).toEqual({ value: '0' })
    expect(parseMoneyInput('   ')).toEqual({ value: '0' })
  })

  it.each([
    ['25', '25'],
    ['25.50', '25.5'],
    ['25,50', '25.5'],
    ['0.000001', '0.000001'],
    ['007', '7'],
    ['0', '0'],
    ['1000000000', '1000000000'],
    ['1000000000.000', '1000000000'],
  ])('accepts %s as %s', (input, expected) => {
    expect(parseMoneyInput(input)).toEqual({ value: expected })
  })

  it.each(['-1', 'abc', '1.0000001', '1,000.50', '1.2.3', '.5', '5.', '1e3', '1 000'])(
    'rejects %s',
    (input) => {
      expect(parseMoneyInput(input).error).toBeTruthy()
    },
  )

  it.each(['1000000000.01', '1000000001', '99999999999'])('rejects %s as too large', (input) => {
    expect(parseMoneyInput(input).error).toMatch(/at most/)
  })
})

describe('decimal helpers', () => {
  it('normalizes decimals', () => {
    expect(normalizeDecimal('025.500')).toBe('25.5')
    expect(normalizeDecimal('0.00')).toBe('0')
    expect(normalizeDecimal(undefined)).toBe('0')
  })

  it('compares decimals by value', () => {
    expect(decimalEquals('25.00', '25')).toBe(true)
    expect(decimalEquals('25.01', '25')).toBe(false)
    expect(decimalEquals(undefined, '0.00')).toBe(true)
  })

  it('maps stored values to form input', () => {
    expect(costLimitToInput('0.00')).toBe('')
    expect(costLimitToInput(undefined)).toBe('')
    expect(costLimitToInput('25.50')).toBe('25.5')
  })
})

describe('formatMoney', () => {
  it('formats with the given currency', () => {
    expect(formatMoney('1234.5', 'USD')).toContain('1,234.50')
    expect(formatMoney('10', 'EUR')).toContain('\u20ac')
  })

  it('shows extra precision for small amounts', () => {
    expect(formatMoney('0.0005', 'USD')).toContain('0.0005')
  })

  it('falls back to USD for an invalid currency code', () => {
    expect(formatMoney('5', 'not-a-code')).toContain('$')
  })

  it('accepts numbers and survives non-numeric input', () => {
    expect(formatMoney(3, 'USD')).toContain('3.00')
    expect(formatMoney('abc', 'USD')).toContain('0.00')
  })
})
