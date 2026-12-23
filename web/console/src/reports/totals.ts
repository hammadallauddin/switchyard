import type { SpendTotal } from '../api/client';

export interface Totals {
  requests: number;
  prompt: number;
  completion: number;
  cost: number;
}

/** sumTotals adds up report rows. */
export function sumTotals(rows: SpendTotal[]): Totals {
  const sum: Totals = { requests: 0, prompt: 0, completion: 0, cost: 0 };
  for (const row of rows) {
    sum.requests += row.requests ?? 0;
    sum.prompt += row.prompt_tokens ?? 0;
    sum.completion += row.completion_tokens ?? 0;
    sum.cost += row.cost_micros ?? 0;
  }
  return sum;
}
