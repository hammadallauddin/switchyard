import { QueryCache, QueryClient } from '@tanstack/react-query';
import type { RouteObject } from 'react-router';
import { ApiError } from './api/client';
import { AppShell } from './layout/AppShell';
import { OverviewPage } from './overview/OverviewPage';
import { ReportsPage } from './reports/ReportsPage';
import { TeamPage } from './teams/TeamPage';
import { TeamsPage } from './teams/TeamsPage';

/** routes are the console's pages, under AppShell. */
export const routes: RouteObject[] = [
  {
    element: <AppShell />,
    children: [
      { index: true, element: <OverviewPage /> },
      { path: 'teams', element: <TeamsPage /> },
      { path: 'teams/:id', element: <TeamPage /> },
      { path: 'reports', element: <ReportsPage /> },
    ],
  },
];

/** newQueryClient signs out when the admin API stops accepting the token. */
export function newQueryClient(onUnauthorized: () => void): QueryClient {
  return new QueryClient({
    queryCache: new QueryCache({
      onError: (error) => {
        if (error instanceof ApiError && error.status === 401) onUnauthorized();
      },
    }),
    defaultOptions: { queries: { retry: 1, staleTime: 10_000 } },
  });
}
