import { useQuery } from '@tanstack/react-query';
import { useState } from 'react';
import type { GroupBy } from '../api/client';
import { useClient } from '../auth/session';
import { monthSoFar } from '../format/date';
import { formatDollars } from '../format/money';
import { sumTotals } from './totals';
import { ErrorText, Field } from '../ui/Field';

const groupings: { value: GroupBy; label: string }[] = [
  { value: 'team', label: 'Team' },
  { value: 'model', label: 'Model' },
  { value: 'day', label: 'Day' },
];

/** ReportsPage totals spend and tokens per team, model or day over a period. */
export function ReportsPage() {
  const client = useClient();
  const [period, setPeriod] = useState(() => monthSoFar(new Date()));
  const [groupBy, setGroupBy] = useState<GroupBy>('team');
  const teams = useQuery({ queryKey: ['teams'], queryFn: () => client.listTeams() });
  const report = useQuery({
    queryKey: ['reports', period.from, period.to, groupBy],
    queryFn: () => client.spendReport(period.from, period.to, groupBy),
    enabled: Boolean(period.from && period.to),
  });

  const teamNames = new Map((teams.data ?? []).map((team) => [team.id, team.name]));
  const rows = report.data?.data ?? [];
  const total = sumTotals(rows);
  const label = groupings.find((g) => g.value === groupBy)?.label ?? 'Group';
  const name = (group: string | undefined) => (groupBy === 'team' ? (teamNames.get(group) ?? group) : group);

  return (
    <section className="space-y-4">
      <h1 className="text-xl font-semibold">Spend reports</h1>
      <div className="flex flex-wrap items-end gap-3 rounded-lg border border-slate-200 bg-white p-4">
        <Field
          label="From"
          type="date"
          value={period.from}
          onChange={(e) => {
            setPeriod({ ...period, from: e.target.value });
          }}
        />
        <Field
          label="To"
          type="date"
          value={period.to}
          onChange={(e) => {
            setPeriod({ ...period, to: e.target.value });
          }}
        />
        <div>
          <label htmlFor="group-by" className="block text-sm font-medium">
            Group by
          </label>
          <select
            id="group-by"
            value={groupBy}
            onChange={(e) => {
              setGroupBy(e.target.value as GroupBy);
            }}
            className="mt-1 rounded border border-slate-300 px-3 py-1.5"
          >
            {groupings.map((g) => (
              <option key={g.value} value={g.value}>
                {g.label}
              </option>
            ))}
          </select>
        </div>
        <p className="text-xs text-slate-500">Whole UTC days, both ends included, at most 366.</p>
      </div>
      <ErrorText error={report.error} />
      <table className="w-full rounded-lg bg-white text-left text-sm shadow-sm">
        <thead className="border-b border-slate-200 text-slate-500">
          <tr>
            <th className="px-3 py-2 font-medium">{label}</th>
            <th className="px-3 py-2 text-right font-medium">Requests</th>
            <th className="px-3 py-2 text-right font-medium">Prompt tokens</th>
            <th className="px-3 py-2 text-right font-medium">Completion tokens</th>
            <th className="px-3 py-2 text-right font-medium">Cost</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((row) => (
            <tr key={row.group} className="border-b border-slate-100">
              <td className="px-3 py-2">{name(row.group)}</td>
              <Numbers
                requests={row.requests ?? 0}
                prompt={row.prompt_tokens ?? 0}
                completion={row.completion_tokens ?? 0}
                cost={row.cost_micros ?? 0}
              />
            </tr>
          ))}
          {report.data && rows.length === 0 && (
            <tr>
              <td colSpan={5} className="px-3 py-6 text-center text-slate-500">
                No usage in this period.
              </td>
            </tr>
          )}
        </tbody>
        {rows.length > 0 && (
          <tfoot className="border-t-2 border-slate-300 font-semibold">
            <tr>
              <td className="px-3 py-2">Total</td>
              <Numbers {...total} />
            </tr>
          </tfoot>
        )}
      </table>
    </section>
  );
}

function Numbers({
  requests,
  prompt,
  completion,
  cost,
}: {
  requests: number;
  prompt: number;
  completion: number;
  cost: number;
}) {
  return (
    <>
      <td className="px-3 py-2 text-right">{requests.toLocaleString('en-US')}</td>
      <td className="px-3 py-2 text-right">{prompt.toLocaleString('en-US')}</td>
      <td className="px-3 py-2 text-right">{completion.toLocaleString('en-US')}</td>
      <td className="px-3 py-2 text-right">{formatDollars(cost)}</td>
    </>
  );
}
