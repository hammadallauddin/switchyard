import type { Page, Route } from '@playwright/test';

// An in-memory admin API with the service's paths and answer shapes, for
// runs without a stack.
interface Team {
  id: string;
  slug: string;
  name: string;
  rps: number;
  burst: number;
  budget_micros: number;
  created_at: string;
  archived_at?: string;
}

interface Key {
  id: string;
  team_id: string;
  name: string;
  prefix: string;
  active: boolean;
  created_at: string;
  revoked_at?: string;
}

export const fakeToken = 'e2e-admin-token';

export async function fakeAdminApi(page: Page): Promise<void> {
  const teams: Team[] = [];
  const keys: Key[] = [];
  let next = 1;
  const now = () => new Date().toISOString();
  const json = (route: Route, status: number, body: unknown) =>
    route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });

  await page.route('**/admin/v1/**', async (route) => {
    const request = route.request();
    if (request.headers().authorization !== `Bearer ${fakeToken}`) {
      return json(route, 401, { error: { code: 'unauthorized', message: 'invalid admin token' } });
    }
    const url = new URL(request.url());
    const path = url.pathname.replace(/^.*\/admin\/v1/, '');
    const method = request.method();
    const body = (request.postDataJSON() ?? {}) as Record<string, unknown>;
    let match: RegExpExecArray | null;

    if (path === '/teams' && method === 'GET') return json(route, 200, { data: teams });
    if (path === '/teams' && method === 'POST') {
      const team: Team = {
        id: `team-${next++}`,
        slug: String(body.slug),
        name: String(body.name),
        rps: Number(body.rps ?? 10),
        burst: Number(body.burst ?? 20),
        budget_micros: Number(body.budget_micros ?? 0),
        created_at: now(),
      };
      teams.push(team);
      return json(route, 201, team);
    }
    if ((match = /^\/teams\/([^/]+)$/.exec(path)) && method === 'GET') {
      const team = teams.find((t) => t.id === match?.[1]);
      return team
        ? json(route, 200, team)
        : json(route, 404, { error: { code: 'not_found', message: 'team not found' } });
    }
    if ((match = /^\/teams\/([^/]+)\/keys$/.exec(path))) {
      const teamId = match[1] ?? '';
      if (method === 'GET') return json(route, 200, { data: keys.filter((k) => k.team_id === teamId) });
      const id = `key-${next++}`;
      const key: Key = {
        id,
        team_id: teamId,
        name: String(body.name),
        prefix: `sk-sy-${id}`,
        active: true,
        created_at: now(),
      };
      keys.push(key);
      return json(route, 201, { ...key, key: `sk-sy-${id}-secret-shown-once` });
    }
    if ((match = /^\/keys\/([^/]+)\/revoke$/.exec(path))) {
      const key = keys.find((k) => k.id === match?.[1]);
      if (!key) return json(route, 404, { error: { code: 'not_found', message: 'key not found' } });
      Object.assign(key, { active: false, revoked_at: now() });
      return json(route, 200, key);
    }
    if (path === '/keys/last-used') return json(route, 200, { data: [] });
    if (path === '/spend/month-to-date') {
      return json(route, 200, {
        team_id: url.searchParams.get('team'),
        month: now().slice(0, 7),
        cost_micros: 0,
      });
    }
    if (path === '/reports/spend')
      return json(route, 200, { group_by: url.searchParams.get('group_by'), data: [] });
    return json(route, 404, { error: { code: 'not_found', message: `no fake for ${method} ${path}` } });
  });
}
