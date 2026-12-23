import { useQuery } from '@tanstack/react-query';
import { useState } from 'react';
import { Link } from 'react-router';
import { useClient } from '../auth/session';
import { formatDollars } from '../format/money';
import { ErrorText } from '../ui/Field';
import { TeamForm } from './TeamForm';

/** TeamsPage lists the teams and creates new ones. */
export function TeamsPage() {
  const client = useClient();
  const teams = useQuery({ queryKey: ['teams'], queryFn: () => client.listTeams() });
  const [creating, setCreating] = useState(false);

  return (
    <section className="space-y-4">
      <div className="flex items-center justify-between">
        <h1 className="text-xl font-semibold">Teams</h1>
        {!creating && (
          <button
            type="button"
            onClick={() => {
              setCreating(true);
            }}
            className="rounded bg-slate-900 px-3 py-1.5 text-white"
          >
            New team
          </button>
        )}
      </div>
      {creating && (
        <TeamForm
          onDone={() => {
            setCreating(false);
          }}
          onCancel={() => {
            setCreating(false);
          }}
        />
      )}
      <ErrorText error={teams.error} />
      {teams.isPending ? (
        <p className="text-slate-500">Loading teams…</p>
      ) : (
        <table className="w-full rounded-lg bg-white text-left text-sm shadow-sm">
          <thead className="border-b border-slate-200 text-slate-500">
            <tr>
              <th className="px-3 py-2 font-medium">Team</th>
              <th className="px-3 py-2 font-medium">Slug</th>
              <th className="px-3 py-2 font-medium">Rate limit</th>
              <th className="px-3 py-2 font-medium">Monthly budget</th>
              <th className="px-3 py-2 font-medium">Status</th>
            </tr>
          </thead>
          <tbody>
            {teams.data?.map((team) => (
              <tr key={team.id} className="border-b border-slate-100 last:border-0">
                <td className="px-3 py-2">
                  <Link to={`/teams/${team.id ?? ''}`} className="font-medium text-blue-700 hover:underline">
                    {team.name}
                  </Link>
                </td>
                <td className="px-3 py-2 font-mono text-xs">{team.slug}</td>
                <td className="px-3 py-2">
                  {team.rps}/s, burst {team.burst}
                </td>
                <td className="px-3 py-2">
                  {team.budget_micros ? formatDollars(team.budget_micros) : 'No budget'}
                </td>
                <td className="px-3 py-2">{team.archived_at ? 'Archived' : 'Active'}</td>
              </tr>
            ))}
            {teams.data?.length === 0 && (
              <tr>
                <td colSpan={5} className="px-3 py-6 text-center text-slate-500">
                  No teams yet.
                </td>
              </tr>
            )}
          </tbody>
        </table>
      )}
    </section>
  );
}
