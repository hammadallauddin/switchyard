import { createContext, useContext } from 'react';
import type { Client } from '../api/client';

// The admin token lives in sessionStorage: it survives a reload but not
// closing the tab, and is never written anywhere else.
export const tokenKey = 'switchyard.admin-token';

export interface Session {
  token: string | null;
  client: Client;
  signIn: (token: string) => void;
  signOut: () => void;
}

export const SessionContext = createContext<Session | null>(null);

/** useSession gives the current session; it must be under a SessionProvider. */
export function useSession(): Session {
  const session = useContext(SessionContext);
  if (!session) throw new Error('useSession needs a SessionProvider');
  return session;
}

/** useClient gives the admin API client. */
export function useClient(): Client {
  return useSession().client;
}
