import { describe, expect, it } from 'vitest';
import { formatDate, isoDay, monthSoFar } from './date';

describe('dates', () => {
  it('formats times as UTC dates', () => {
    expect(formatDate('2026-12-31T23:30:00Z')).toBe('31 Dec 2026');
    expect(formatDate(undefined)).toBe('—');
    expect(formatDate('not a date', 'n/a')).toBe('n/a');
  });

  it('gives the month so far in UTC', () => {
    expect(isoDay(new Date('2026-12-23T05:00:00Z'))).toBe('2026-12-23');
    expect(monthSoFar(new Date('2026-12-23T05:00:00Z'))).toEqual({ from: '2026-12-01', to: '2026-12-23' });
  });
});
