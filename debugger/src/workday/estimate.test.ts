import { describe, expect, it } from 'vitest'
import { formatEstimate, parseEstimate, suggestEstimates } from './estimate'

// The estimate field reads what a human types, not what a spinner clicks.

describe('parseEstimate', () => {
  it('reads bare minutes and explicit units in ru and en', () => {
    expect(parseEstimate('90')).toBe(90)
    expect(parseEstimate('90м')).toBe(90)
    expect(parseEstimate('45 мин')).toBe(45)
    expect(parseEstimate('1ч')).toBe(60)
    expect(parseEstimate('2h')).toBe(120)
    expect(parseEstimate('30min')).toBe(30)
    expect(parseEstimate('1.5ч')).toBe(90)
    expect(parseEstimate('1,5 ч')).toBe(90)
  })

  it('sums compound durations with or without spaces', () => {
    expect(parseEstimate('1ч 30м')).toBe(90)
    expect(parseEstimate('1ч30м')).toBe(90)
    expect(parseEstimate('1h 30m')).toBe(90)
    expect(parseEstimate('2 ч 15 мин')).toBe(135)
  })

  it('reads «1:30» as hours:minutes', () => {
    expect(parseEstimate('1:30')).toBe(90)
    expect(parseEstimate('0:45')).toBe(45)
  })

  it('rejects noise, keeps empty as null', () => {
    expect(parseEstimate('')).toBeNull()
    expect(parseEstimate('через час')).toBeNull()
    expect(parseEstimate('abc')).toBeNull()
  })

  it('does not eat foreign letter tails («1 чт» is not an hour)', () => {
    expect(parseEstimate('1 чт')).toBeNull()
  })
})

describe('formatEstimate', () => {
  it('renders the canonical human form', () => {
    expect(formatEstimate(90)).toBe('1ч 30м')
    expect(formatEstimate(60)).toBe('1ч')
    expect(formatEstimate(45)).toBe('45м')
    expect(formatEstimate(120)).toBe('2ч')
    expect(formatEstimate(0)).toBe('')
  })
})

describe('suggestEstimates', () => {
  it('offers the common set on an empty field', () => {
    expect(suggestEstimates('')).toEqual([15, 30, 45, 60, 90, 120, 180, 240])
  })

  it('leads with what the text parsed to', () => {
    expect(suggestEstimates('1ч')[0]).toBe(60)
    expect(suggestEstimates('1ч 30м')[0]).toBe(90)
  })

  it('stays a short list', () => {
    expect(suggestEstimates('1ч').length).toBeLessThanOrEqual(8)
    expect(suggestEstimates('').length).toBeLessThanOrEqual(8)
  })
})
