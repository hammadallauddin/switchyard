const dates = new Intl.DateTimeFormat('en-GB', { dateStyle: 'medium', timeZone: 'UTC' });

/** formatDate shows an RFC 3339 time as a UTC date; fallback when there is none. */
export function formatDate(value: string | undefined, fallback = '—'): string {
  if (!value) return fallback;
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? fallback : dates.format(date);
}
