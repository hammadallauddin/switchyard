import { QueryClientProvider } from '@tanstack/react-query';
import { render } from '@testing-library/react';
import { createMemoryRouter } from 'react-router';
import { RouterProvider } from 'react-router/dom';
import { vi, type Mock } from 'vitest';
import type { Client } from '../api/client';
import { TestSession } from '../auth/SessionProvider';
import { newQueryClient, routes } from '../routes';

export type FakeClient = { [K in keyof Client]: Mock<Client[K]> };

/** fakeClient is a Client whose calls reject until a test answers them. */
export function fakeClient(): FakeClient {
  const unanswered = () => Promise.reject(new Error('not answered in this test'));
  return {
    listTeams: vi.fn(unanswered),
    getTeam: vi.fn(unanswered),
    createTeam: vi.fn(unanswered),
    updateTeam: vi.fn(unanswered),
    archiveTeam: vi.fn(unanswered),
    listKeys: vi.fn(unanswered),
    createKey: vi.fn(unanswered),
    revokeKey: vi.fn(unanswered),
    monthToDate: vi.fn(unanswered),
    spendReport: vi.fn(unanswered),
    keysLastUsed: vi.fn(unanswered),
  };
}

/** renderAt renders the console at path with client answering. */
export function renderAt(path: string, client: FakeClient, onSignOut = () => undefined) {
  const queries = newQueryClient(onSignOut);
  queries.setDefaultOptions({ queries: { retry: false } });
  const router = createMemoryRouter(routes, { initialEntries: [path] });
  return render(
    <TestSession client={client} onSignOut={onSignOut}>
      <QueryClientProvider client={queries}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestSession>,
  );
}
