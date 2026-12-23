// A typed client for the admin API (/admin/v1). Types come from the
// service's OpenAPI document (npm run gen:api).
import type { components } from './schema';

type Schemas = components['schemas'];
export type Team = Schemas['Team'];
export type APIKey = Schemas['APIKey'];
export type CreateTeamRequest = Schemas['CreateTeamRequest'];
export type UpdateTeamRequest = Schemas['UpdateTeamRequest'];
export type IssueKeyRequest = Schemas['IssueKeyRequest'];
export type MonthSpend = Schemas['MonthSpend'];
export type SpendReport = Schemas['SpendReport'];
export type SpendTotal = Schemas['SpendTotal'];
export type KeyActivity = Schemas['KeyActivity'];
export type GroupBy = 'team' | 'model' | 'day';

/** An error the admin API answered with, or a failure to reach it. */
export class ApiError extends Error {
  readonly status: number;
  readonly code: string;

  constructor(status: number, code: string, message: string) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
  }

  /**
   * Per-field messages from a 400. The service lists one problem per line
   * as `field: message`, the first line prefixed by the operation
   * (`create team: slug: ...`).
   */
  fieldErrors(): Record<string, string> {
    const fields: Record<string, string> = {};
    if (this.status !== 400) return fields;
    for (const line of this.message.split('\n')) {
      const match = /(?:^|: )([a-z_]+): (.+)$/.exec(line);
      if (match?.[1] && match[2]) fields[match[1]] = match[2];
    }
    return fields;
  }
}

/** A newly issued key: its record and the secret, shown only once. */
export interface IssuedKey {
  key: APIKey;
  plaintext: string;
}

export interface Client {
  listTeams: () => Promise<Team[]>;
  getTeam: (id: string) => Promise<Team>;
  createTeam: (team: CreateTeamRequest) => Promise<Team>;
  updateTeam: (id: string, changes: UpdateTeamRequest) => Promise<Team>;
  archiveTeam: (id: string) => Promise<Team>;
  listKeys: (teamId: string) => Promise<APIKey[]>;
  createKey: (teamId: string, key: IssueKeyRequest) => Promise<IssuedKey>;
  revokeKey: (id: string) => Promise<APIKey>;
  monthToDate: (teamId: string, month?: string) => Promise<MonthSpend>;
  spendReport: (from: string, to: string, groupBy: GroupBy) => Promise<SpendReport>;
  keysLastUsed: () => Promise<KeyActivity[]>;
}

/** createClient talks to the admin API at baseUrl with the token getToken returns. */
export function createClient(baseUrl: string, getToken: () => string | null): Client {
  async function call<T>(method: string, path: string, body?: unknown): Promise<T> {
    const headers: Record<string, string> = { Accept: 'application/json' };
    const token = getToken();
    if (token) headers.Authorization = `Bearer ${token}`;
    if (body !== undefined) headers['Content-Type'] = 'application/json';

    let response: Response;
    try {
      response = await fetch(`${baseUrl}/admin/v1${path}`, {
        method,
        headers,
        body: body === undefined ? undefined : JSON.stringify(body),
      });
    } catch {
      throw new ApiError(0, 'network_error', 'The admin API could not be reached.');
    }
    const payload: unknown = await response.json().catch(() => undefined);
    if (!response.ok) {
      const error = (payload as Schemas['ErrorResponse'] | undefined)?.error;
      throw new ApiError(
        response.status,
        error?.code ?? 'unknown_error',
        error?.message ?? `The admin API answered ${response.status}.`,
      );
    }
    return payload as T;
  }

  const id = encodeURIComponent;
  return {
    listTeams: async () => (await call<Schemas['TeamList']>('GET', '/teams')).data ?? [],
    getTeam: (teamId) => call('GET', `/teams/${id(teamId)}`),
    createTeam: (team) => call('POST', '/teams', team),
    updateTeam: (teamId, changes) => call('PATCH', `/teams/${id(teamId)}`, changes),
    archiveTeam: (teamId) => call('POST', `/teams/${id(teamId)}/archive`),
    listKeys: async (teamId) =>
      (await call<Schemas['APIKeyList']>('GET', `/teams/${id(teamId)}/keys`)).data ?? [],
    createKey: async (teamId, key) => {
      const { key: plaintext = '', ...record } = await call<Schemas['IssuedAPIKey']>(
        'POST',
        `/teams/${id(teamId)}/keys`,
        key,
      );
      return { key: record, plaintext };
    },
    revokeKey: (keyId) => call('POST', `/keys/${id(keyId)}/revoke`),
    monthToDate: (teamId, month) => {
      const query = new URLSearchParams({ team: teamId });
      if (month) query.set('month', month);
      return call('GET', `/spend/month-to-date?${query.toString()}`);
    },
    spendReport: (from, to, groupBy) =>
      call('GET', `/reports/spend?${new URLSearchParams({ from, to, group_by: groupBy }).toString()}`),
    keysLastUsed: async () => (await call<Schemas['KeyActivityList']>('GET', '/keys/last-used')).data ?? [],
  };
}
