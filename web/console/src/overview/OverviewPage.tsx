import { useQuery } from '@tanstack/react-query';
import { useState } from 'react';
import { Link } from 'react-router';
import { useClient } from '../auth/session';
import { monthSoFar } from '../format/date';
import { formatDollars } from '../format/money';
import { sumTotals } from '../reports/totals';
import { ErrorText } from '../ui/Field';

/** Share of a budget at which a team is flagged. */
export const warnAt = 0.8;

/** OverviewPage shows this month's spend, and each team against its budget. */
export function OverviewPage() {
  const client = useClient();
  const [period] = useState(() => monthSoFar(new Date()));
  const teams = useQuery({ queryKey: ['teams'], queryFn: () => client.listTeams() });
  const spend = useQuery({
    queryKey: ['reports', period.from, period.to, 'team'],
    queryFn: () => client.spendReport(period.from, period.to, 'team'),
  });

  const byTeam = new Map((spend.data?.data ?? []).map((total) => [total.group, total]));
  const sum = sumTotals(spend.data?.data ?? []);
  const totals = { cost: sum.cost, requests: sum.requests, tokens: sum.prompt + sum.completion };
  const active = (teams.data ?? []).filter((team) => !team.archived_at);

  return (
    <section className="space-y-6">
      <h1 className="text-xl font-semibold">
        This month{' '}
        <span className="text-sm font-normal text-slate-500">
          ({period.from} to {period.to}, UTC)
        </span>
      </h1>
      <ErrorText error={teams.error ?? spend.error} />
      <dl className="grid grid-cols-1 gap-4 md:grid-cols-3">
        <Card label="Spend" value={formatDollars(totals.cost)} />
        <Card label="Requests" value={totals.requests.toLocaleString('en-US')} />
        <Card label="Tokens" value={totals.tokens.toLocaleString('en-US')} />
      </dl>
      <table className="w-full rounded-lg bg-white text-left text-sm shadow-sm">
        <thead className="border-b border-slate-200 text-slate-500">
          <tr>
            <th className="px-3 py-2 font-medium">Team</th>
            <th className="px-3 py-2 font-medium">Spent</th>
            <th className="px-3 py-2 font-medium">Budget</th>
            <th className="px-3 py-2 font-medium">Used</th>
          </tr>
        </thead>
        <tbody>
          {active.map((team) => {
            const spent = byTeam.get(team.id)?.cost_micros ?? 0;
            const budget = team.budget_micros ?? 0;
            const used = budget ? spent / budget : 0;
            return (
              <tr key={team.id} className="border-b border-slate-100 last:border-0">
                <td className="px-3 py-2">
                  <Link to={`/teams/${team.id ?? ''}`} className="text-blue-700 hover:underline">
                    {team.name}
                  </Link>
                </td>
                <td className="px-3 py-2">{formatDollars(spent)}</td>
                <td className="px-3 py-2">{budget ? formatDollars(budget) : 'No budget'}</td>
                <td className="px-3 py-2">
                  {budget ? <Usage share={used} /> : <span className="text-slate-400">—</span>}
                </td>
              </tr>
            );
          })}
          {teams.data && active.length === 0 && (
            <tr>
              <td colSpan={4} className="px-3 py-6 text-center text-slate-500">
                No active teams.
              </td>
            </tr>
          )}
        </tbody>
      </table>
      <p className="text-xs text-slate-500">
        From the ledger, which can trail live traffic by a few seconds. Budgets are enforced on live spend.
      </p>
    </section>
  );
}

function Usage({ share }: { share: number }) {
  const percent = Math.round(share * 100);
  const flag = share >= 1 ? 'Over budget' : share >= warnAt ? 'Over 80%' : null;
  return (
    <span className="inline-flex items-center gap-2">
      <span className="h-2 w-24 overflow-hidden rounded bg-slate-200" aria-hidden="true">
        <span
          className={`block h-full ${share >= warnAt ? 'bg-red-600' : 'bg-emerald-600'}`}
          style={{ width: `${Math.min(percent, 100)}%` }}
        />
      </span>
      {percent}%
      {flag && (
        <span className="rounded bg-red-100 px-1.5 py-0.5 text-xs font-medium text-red-800">{flag}</span>
      )}
    </span>
  );
}

function Card({ label, value }: { label: string; value: string }) {
  return (
    <div className="rounded-lg bg-white p-4 shadow-sm">
      <dt className="text-xs text-slate-500">{label}</dt>
      <dd className="text-2xl font-semibold">{value}</dd>
    </div>
  );
}
