import { useState, type SubmitEvent, type ReactNode } from 'react';
import { ApiError, createClient } from '../api/client';
import { useSession } from './session';

/** TokenGate asks for the admin token, checks it, then shows its children. */
export function TokenGate({ children }: { children: ReactNode }) {
  const { token, signIn } = useSession();
  const [draft, setDraft] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [checking, setChecking] = useState(false);

  if (token) return children;

  async function submit(event: SubmitEvent<HTMLFormElement>) {
    event.preventDefault();
    const candidate = draft.trim();
    if (!candidate) return;
    setChecking(true);
    setError(null);
    try {
      await createClient('', () => candidate).listTeams();
      signIn(candidate);
    } catch (e) {
      setError(
        e instanceof ApiError && e.status === 401
          ? 'That token was not accepted.'
          : e instanceof Error
            ? e.message
            : 'Sign-in failed.',
      );
    } finally {
      setChecking(false);
    }
  }

  return (
    <main className="mx-auto mt-24 max-w-sm rounded-lg border border-slate-200 bg-white p-6 shadow-sm">
      <h1 className="text-lg font-semibold">Switchyard console</h1>
      <form className="mt-4 space-y-3" onSubmit={(e) => void submit(e)}>
        <label className="block text-sm font-medium" htmlFor="admin-token">
          Admin token
        </label>
        <input
          id="admin-token"
          type="password"
          autoComplete="off"
          className="w-full rounded border border-slate-300 px-3 py-2"
          value={draft}
          onChange={(e) => {
            setDraft(e.target.value);
          }}
        />
        <p className="text-xs text-slate-500">Kept in this tab only, until you sign out or close it.</p>
        {error && (
          <p role="alert" className="text-sm text-red-700">
            {error}
          </p>
        )}
        <button
          type="submit"
          disabled={checking}
          className="w-full rounded bg-slate-900 px-3 py-2 text-white disabled:opacity-50"
        >
          {checking ? 'Checking…' : 'Sign in'}
        </button>
      </form>
    </main>
  );
}
