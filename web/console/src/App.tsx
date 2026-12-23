import { QueryClientProvider } from '@tanstack/react-query';
import { useState } from 'react';
import { createBrowserRouter } from 'react-router';
import { RouterProvider } from 'react-router/dom';
import { useSession } from './auth/session';
import { SessionProvider } from './auth/SessionProvider';
import { TokenGate } from './auth/TokenGate';
import { newQueryClient, routes } from './routes';

function Console() {
  const { signOut } = useSession();
  const [queries] = useState(() => newQueryClient(signOut));
  const [router] = useState(() => createBrowserRouter(routes, { basename: import.meta.env.BASE_URL }));
  return (
    <QueryClientProvider client={queries}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  );
}

/** App is the console: sign-in first, then the pages. */
export function App() {
  return (
    <SessionProvider>
      <TokenGate>
        <Console />
      </TokenGate>
    </SessionProvider>
  );
}
