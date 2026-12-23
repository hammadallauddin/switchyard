import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useState, type SubmitEvent } from 'react';
import type { APIKey, IssuedKey } from '../api/client';
import { useClient } from '../auth/session';
import { formatDate } from '../format/date';
import { ConfirmButton } from '../ui/Confirm';
import { ErrorText, Field } from '../ui/Field';

/** KeysPanel lists a team's API keys, issues new ones and revokes them. */
export function KeysPanel({ teamId, archived }: { teamId: string; archived: boolean }) {
  const client = useClient();
  const queries = useQueryClient();
  const keys = useQuery({ queryKey: ['teams', teamId, 'keys'], queryFn: () => client.listKeys(teamId) });
  const activity = useQuery({ queryKey: ['keys', 'last-used'], queryFn: () => client.keysLastUsed() });
  // The plaintext is held in component state only: once dismissed it is gone.
  const [issued, setIssued] = useState<IssuedKey | null>(null);

  const revoke = useMutation({
    mutationFn: (key: APIKey) => client.revokeKey(key.id ?? ''),
    onSuccess: () => queries.invalidateQueries({ queryKey: ['teams', teamId, 'keys'] }),
  });

  const lastUsed = new Map((activity.data ?? []).map((a) => [a.key_id, a.last_used_at]));
  return (
    <section className="space-y-3">
      <h2 className="text-lg font-semibold">API keys</h2>
      {issued ? (
        <NewKey
          issued={issued}
          onDismiss={() => {
            setIssued(null);
          }}
        />
      ) : (
        !archived && <IssueKeyForm teamId={teamId} onIssued={setIssued} />
      )}
      <ErrorText error={keys.error ?? revoke.error} />
      <table className="w-full rounded-lg bg-white text-left text-sm shadow-sm">
        <thead className="border-b border-slate-200 text-slate-500">
          <tr>
            <th className="px-3 py-2 font-medium">Name</th>
            <th className="px-3 py-2 font-medium">Prefix</th>
            <th className="px-3 py-2 font-medium">Created</th>
            <th className="px-3 py-2 font-medium">Expires</th>
            <th className="px-3 py-2 font-medium">Last used</th>
            <th className="px-3 py-2 font-medium">Status</th>
            <th className="px-3 py-2" />
          </tr>
        </thead>
        <tbody>
          {keys.data?.map((key) => (
            <tr key={key.id} className="border-b border-slate-100 last:border-0">
              <td className="px-3 py-2">{key.name}</td>
              <td className="px-3 py-2 font-mono text-xs">{key.prefix}…</td>
              <td className="px-3 py-2">{formatDate(key.created_at)}</td>
              <td className="px-3 py-2">{key.expires_at ? formatDate(key.expires_at) : 'Never'}</td>
              <td className="px-3 py-2">{formatDate(lastUsed.get(key.id), 'Not yet')}</td>
              <td className="px-3 py-2">{key.revoked_at ? 'Revoked' : key.active ? 'Active' : 'Expired'}</td>
              <td className="px-3 py-2 text-right">
                {!key.revoked_at && (
                  <ConfirmButton
                    label="Revoke"
                    question={`Revoke key ${key.name ?? ''}?`}
                    disabled={revoke.isPending}
                    onConfirm={() => {
                      revoke.mutate(key);
                    }}
                  />
                )}
              </td>
            </tr>
          ))}
          {keys.data?.length === 0 && (
            <tr>
              <td colSpan={7} className="px-3 py-6 text-center text-slate-500">
                No keys yet.
              </td>
            </tr>
          )}
        </tbody>
      </table>
    </section>
  );
}

function IssueKeyForm({ teamId, onIssued }: { teamId: string; onIssued: (key: IssuedKey) => void }) {
  const client = useClient();
  const queries = useQueryClient();
  const [name, setName] = useState('');
  const [expires, setExpires] = useState('');
  const issue = useMutation({
    mutationFn: () =>
      client.createKey(teamId, {
        name,
        ...(expires ? { expires_at: new Date(`${expires}T00:00:00Z`).toISOString() } : {}),
      }),
    onSuccess: async (key) => {
      setName('');
      setExpires('');
      onIssued(key);
      await queries.invalidateQueries({ queryKey: ['teams', teamId, 'keys'] });
    },
  });

  function submit(event: SubmitEvent<HTMLFormElement>) {
    event.preventDefault();
    issue.mutate();
  }

  return (
    <form
      onSubmit={submit}
      aria-label="Issue key"
      className="flex flex-wrap items-end gap-3 rounded-lg border border-slate-200 bg-white p-4"
    >
      <Field
        label="Key name"
        value={name}
        required
        onChange={(e) => {
          setName(e.target.value);
        }}
      />
      <Field
        label="Expires (optional)"
        type="date"
        value={expires}
        onChange={(e) => {
          setExpires(e.target.value);
        }}
      />
      <button
        type="submit"
        disabled={issue.isPending}
        className="rounded bg-slate-900 px-3 py-1.5 text-white disabled:opacity-50"
      >
        Issue key
      </button>
      <ErrorText error={issue.error} />
    </form>
  );
}

function NewKey({ issued, onDismiss }: { issued: IssuedKey; onDismiss: () => void }) {
  const [copied, setCopied] = useState(false);
  return (
    <div role="status" className="space-y-2 rounded-lg border border-amber-300 bg-amber-50 p-4">
      <p className="font-medium">Copy the key for {issued.key.name} now. It is shown only once.</p>
      <code className="block rounded bg-white px-3 py-2 font-mono text-sm break-all">{issued.plaintext}</code>
      <div className="flex gap-2">
        <button
          type="button"
          onClick={() => {
            void navigator.clipboard.writeText(issued.plaintext).then(() => {
              setCopied(true);
            });
          }}
          className="rounded bg-slate-900 px-3 py-1.5 text-white"
        >
          {copied ? 'Copied' : 'Copy'}
        </button>
        <button type="button" onClick={onDismiss} className="rounded px-3 py-1.5 text-slate-700">
          I have saved it
        </button>
      </div>
    </div>
  );
}
