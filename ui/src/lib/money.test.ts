import { describe, it, expect } from 'vitest'
import { parseMoneyInput, formatMoney, formatCost, formatIntegerString, effectiveMoneyInput, costLimitToInput, decimalEquals, normalizeDecimal } from './utils'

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
    ['.5', '0.5'],
    ['5.', '5'],
  ])('accepts %s as %s', (input, expected) => {
    expect(parseMoneyInput(input)).toEqual({ value: expected })
  })

  it.each(['-1', 'abc', '1.0000001', '1,000.50', '1.2.3', '.', '1e3', '1 000'])(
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

describe('formatMoney precision', () => {
  it.each([
    ['1.000001', '1.000001'],
    ['25', '25.00'],
    ['25.5', '25.50'],
    ['0.0001', '0.0001'],
    ['1234.123456', '1,234.123456'],
  ])('formats %s', (input, expected) => {
    expect(formatMoney(input, 'USD')).toBe(`$${expected}`)
  })
})

describe('formatIntegerString', () => {
  it('groups digits without precision loss above MAX_SAFE_INTEGER', () => {
    expect(formatIntegerString('9007199254740993')).toBe('9,007,199,254,740,993')
    expect(formatIntegerString('1000')).toBe('1,000')
    expect(formatIntegerString('0')).toBe('0')
    expect(formatIntegerString('999')).toBe('999')
  })
})

describe('effectiveMoneyInput', () => {
  it('parses the draft when available', () => {
    expect(effectiveMoneyInput('12,5', true, '1.00')).toEqual({ value: '12.5' })
  })
  it('ignores an invalid or non-zero draft when locked', () => {
    expect(effectiveMoneyInput('abc', false, '25.00')).toEqual({ value: '25' })
    expect(effectiveMoneyInput('99', false)).toEqual({ value: '0' })
  })
})

describe('locale-aware money and integers', () => {
  it('formats money per locale', () => {
    expect(formatMoney('1234.5', 'EUR', 'de-DE')).toBe('1.234,50\u00a0\u20ac')
    expect(formatMoney('1234.5', 'USD', 'en-US')).toBe('$1,234.50')
    expect(formatMoney('12345.5', 'EUR', 'es-ES')).toBe('12.345,50\u00a0\u20ac')
    expect(formatMoney('12345678.5', 'INR', 'hi-IN')).toBe('\u20b91,23,45,678.50')
  })

  it('keeps full precision for large amounts', () => {
    expect(formatMoney('10000000000.000001', 'USD', 'en-US')).toBe('$10,000,000,000.000001')
    expect(formatMoney('10000000000.000001', 'EUR', 'de-DE')).toBe('10.000.000.000,000001\u00a0\u20ac')
  })

  it('groups integer strings per locale', () => {
    expect(formatIntegerString('9007199254740993', 'en-US')).toBe('9,007,199,254,740,993')
    expect(formatIntegerString('12345678', 'hi-IN')).toBe('1,23,45,678')
    expect(formatIntegerString('12345', 'es-ES')).toBe('12.345')
    expect(formatIntegerString('9007199254740993', 'de-DE')).toBe('9.007.199.254.740.993')
  })
})

describe('formatCost', () => {
  it.each([
    [1234.5, 'USD', '$1,234.50'],
    [0.5, 'USD', '$0.50'],
    [0.123456, 'USD', '$0.1235'],
    [0.000123, 'EUR', '\u20ac0.000123'],
    [12.5, 'EUR', '\u20ac12.50'],
    [-0.25, 'EUR', '-\u20ac0.25'],
    [1234, 'JPY', '\u00a51,234.00'],
    [0.000123, 'JPY', '\u00a50.000123'],
    [2, 'XYZ', 'XYZ\u00a02.00'],
  ])('formats %s %s', (amount, currency, expected) => {
    expect(formatCost(amount, currency)).toBe(expected)
  })

  it('writes a code Intl refuses after the bare number', () => {
    expect(formatCost(0.000123, 'E1')).toBe('0.000123 E1')
  })
})
