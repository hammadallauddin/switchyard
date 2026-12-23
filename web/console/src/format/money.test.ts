import { describe, expect, it } from 'vitest';
import { dollarsToMicros, formatDollars, microsToDollars } from './money';

describe('money', () => {
  it('formats micro-dollars as dollars', () => {
    expect(formatDollars(300_000_000)).toBe('$300.00');
    expect(formatDollars(1_234_500_000)).toBe('$1,234.50');
    expect(formatDollars(undefined)).toBe('$0.00');
  });

  it('reads typed dollar amounts', () => {
    expect(dollarsToMicros('12.5')).toBe(12_500_000);
    expect(dollarsToMicros(' $1,000 ')).toBe(1_000_000_000);
    expect(dollarsToMicros('')).toBeNaN();
    expect(dollarsToMicros('-3')).toBeNaN();
    expect(dollarsToMicros('ten')).toBeNaN();
    expect(microsToDollars(12_500_000)).toBe('12.5');
  });
});
