import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useState } from 'react';
import { Link, useParams } from 'react-router';
import { useClient } from '../auth/session';
import { KeysPanel } from '../keys/KeysPanel';
import { formatDollars } from '../format/money';
import { ConfirmButton } from '../ui/Confirm';
import { ErrorText } from '../ui/Field';
import { TeamForm } from './TeamForm';

/** TeamPage shows one team: its limits, this month's spend and its keys. */
export function TeamPage() {
  const { id = '' } = useParams();
  const client = useClient();
  const queries = useQueryClient();
  const team = useQuery({ queryKey: ['teams', id], queryFn: () => client.getTeam(id) });
  const spend = useQuery({ queryKey: ['spend', id], queryFn: () => client.monthToDate(id) });
  const [editing, setEditing] = useState(false);
  const archive = useMutation({
    mutationFn: () => client.archiveTeam(id),
    onSuccess: () => queries.invalidateQueries({ queryKey: ['teams'] }),
  });

  if (team.isPending) return <p className="text-slate-500">Loading team…</p>;
  if (!team.data) return <ErrorText error={team.error} />;

  const current = team.data;
  const archived = Boolean(current.archived_at);
  const budget = current.budget_micros ?? 0;
  const spent = spend.data?.cost_micros ?? 0;
  return (
    <div className="space-y-6">
      <Link to="/teams" className="text-sm text-blue-700 hover:underline">
        ← Teams
      </Link>
      <div className="flex items-start justify-between">
        <div>
          <h1 className="text-xl font-semibold">{current.name}</h1>
          <p className="font-mono text-xs text-slate-500">
            {current.slug} · {current.id}
          </p>
        </div>
        {archived ? (
          <span className="rounded bg-slate-200 px-2 py-1 text-sm">Archived</span>
        ) : (
          <div className="flex items-center gap-4">
            {!editing && (
              <button
                type="button"
                onClick={() => {
                  setEditing(true);
                }}
                className="text-sm text-blue-700 hover:underline"
              >
                Edit limits
              </button>
            )}
            <ConfirmButton
              label="Archive team"
              question={`Archive ${current.name ?? 'this team'}? Its keys stop working.`}
              disabled={archive.isPending}
              onConfirm={() => {
                archive.mutate();
              }}
            />
          </div>
        )}
      </div>
      <ErrorText error={archive.error} />
      {editing ? (
        <TeamForm
          team={current}
          onDone={() => {
            setEditing(false);
          }}
          onCancel={() => {
            setEditing(false);
          }}
        />
      ) : (
        <dl className="grid grid-cols-2 gap-4 rounded-lg bg-white p-4 shadow-sm md:grid-cols-4">
          <Stat label="Requests per second" value={String(current.rps)} />
          <Stat label="Burst" value={String(current.burst)} />
          <Stat label="Monthly budget" value={budget ? formatDollars(budget) : 'No budget'} />
          <Stat
            label="Spent this month"
            value={
              spend.isPending
                ? '…'
                : `${formatDollars(spent)}${budget ? ` (${Math.round((spent / budget) * 100)}%)` : ''}`
            }
          />
        </dl>
      )}
      <KeysPanel teamId={id} archived={archived} />
    </div>
  );
}

function Stat({ label, value }: { label: string; value: string }) {
  return (
    <div>
      <dt className="text-xs text-slate-500">{label}</dt>
      <dd className="text-lg font-medium">{value}</dd>
    </div>
  );
}
