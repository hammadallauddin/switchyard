import { useCallback, useMemo, useState, type ReactNode } from 'react';
import { createClient, type Client } from '../api/client';
import { SessionContext, tokenKey } from './session';

/** SessionProvider holds the admin token and the client that sends it. */
export function SessionProvider({ children, baseUrl = '' }: { children: ReactNode; baseUrl?: string }) {
  const [token, setToken] = useState(() => sessionStorage.getItem(tokenKey));
  const signIn = useCallback((next: string) => {
    sessionStorage.setItem(tokenKey, next);
    setToken(next);
  }, []);
  const signOut = useCallback(() => {
    sessionStorage.removeItem(tokenKey);
    setToken(null);
  }, []);
  const client = useMemo(() => createClient(baseUrl, () => sessionStorage.getItem(tokenKey)), [baseUrl]);
  const session = useMemo(() => ({ token, client, signIn, signOut }), [token, client, signIn, signOut]);
  return <SessionContext value={session}>{children}</SessionContext>;
}

/** TestSession provides a fixed client, for tests. */
export function TestSession({
  client,
  onSignOut = () => undefined,
  children,
}: {
  client: Client;
  onSignOut?: () => void;
  children: ReactNode;
}) {
  const session = useMemo(
    () => ({ token: 'test-token', client, signIn: () => undefined, signOut: onSignOut }),
    [client, onSignOut],
  );
  return <SessionContext value={session}>{children}</SessionContext>;
}
