// Amounts are micro-dollars (1 USD = 1,000,000) everywhere in the API.
const dollars = new Intl.NumberFormat('en-US', { style: 'currency', currency: 'USD' });

/** formatDollars shows micro-dollars as dollars, for example $1,234.50. */
export function formatDollars(micros: number | undefined): string {
  return dollars.format((micros ?? 0) / 1_000_000);
}

/** dollarsToMicros reads a dollar amount typed by a person; NaN when it is not a number. */
export function dollarsToMicros(text: string): number {
  const trimmed = text.trim().replace(/^\$/, '').replaceAll(',', '');
  if (trimmed === '' || !/^\d+(\.\d+)?$/.test(trimmed)) return Number.NaN;
  return Math.round(Number(trimmed) * 1_000_000);
}

/** microsToDollars is the plain number a form field shows, for example 300 or 12.5. */
export function microsToDollars(micros: number | undefined): string {
  return String((micros ?? 0) / 1_000_000);
}
