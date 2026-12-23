import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';
import { ApiError } from '../api/client';
import { fakeClient, renderAt } from '../test/render';

const team = { id: 't1', slug: 'support', name: 'Support', rps: 20, burst: 40, budget_micros: 300_000_000 };
const laptop = {
  id: 'k1',
  team_id: 't1',
  name: 'laptop',
  prefix: 'sk-sy-ab',
  active: true,
  created_at: '2026-12-01T10:00:00Z',
};

function teamClient() {
  const client = fakeClient();
  client.getTeam.mockResolvedValue(team);
  client.monthToDate.mockResolvedValue({ team_id: 't1', month: '2026-12', cost_micros: 75_000_000 });
  client.listKeys.mockResolvedValue([laptop]);
  client.keysLastUsed.mockResolvedValue([
    { key_id: 'k1', team_id: 't1', last_used_at: '2026-12-22T08:00:00Z' },
  ]);
  return client;
}

describe('TeamPage', () => {
  it('shows the team, its spend and its keys', async () => {
    renderAt('/teams/t1', teamClient());

    expect(await screen.findByRole('heading', { name: 'Support' })).toBeInTheDocument();
    expect(screen.getByText('$300.00')).toBeInTheDocument();
    expect(await screen.findByText('$75.00 (25%)')).toBeInTheDocument();
    const row = (await screen.findByText('laptop')).closest('tr') as HTMLElement;
    expect(within(row).getByText('sk-sy-ab…')).toBeInTheDocument();
    expect(within(row).getByText('1 Dec 2026')).toBeInTheDocument();
    expect(await within(row).findByText('22 Dec 2026')).toBeInTheDocument();
    expect(within(row).getByText('Never')).toBeInTheDocument();
  });

  it('shows plaintext exactly once', async () => {
    const client = teamClient();
    client.createKey.mockResolvedValue({
      key: { id: 'k2', name: 'ci', prefix: 'sk-sy-cd', active: true },
      plaintext: 'sk-sy-cd-very-secret',
    });
    renderAt('/teams/t1', client);
    const user = userEvent.setup();

    const form = await screen.findByRole('form', { name: 'Issue key' });
    await user.type(within(form).getByLabelText('Key name'), 'ci');
    await user.type(within(form).getByLabelText('Expires (optional)'), '2027-06-30');
    await user.click(within(form).getByRole('button', { name: 'Issue key' }));

    const shown = await screen.findByRole('status');
    expect(shown).toHaveTextContent('sk-sy-cd-very-secret');
    expect(client.createKey).toHaveBeenCalledWith('t1', {
      name: 'ci',
      expires_at: '2027-06-30T00:00:00.000Z',
    });
    expect(screen.queryByRole('form', { name: 'Issue key' })).not.toBeInTheDocument();
    await user.click(within(shown).getByRole('button', { name: 'Copy' }));
    expect(await navigator.clipboard.readText()).toBe('sk-sy-cd-very-secret');
    expect(await within(shown).findByRole('button', { name: 'Copied' })).toBeInTheDocument();

    await user.click(within(shown).getByRole('button', { name: 'I have saved it' }));
    expect(screen.queryByText('sk-sy-cd-very-secret')).not.toBeInTheDocument();
    expect(screen.getByRole('form', { name: 'Issue key' })).toBeInTheDocument();
  });

  it('revoke confirms', async () => {
    const client = teamClient();
    client.revokeKey.mockResolvedValue({ ...laptop, active: false, revoked_at: '2026-12-23T00:00:00Z' });
    renderAt('/teams/t1', client);
    const user = userEvent.setup();

    const row = (await screen.findByText('laptop')).closest('tr') as HTMLElement;
    await user.click(within(row).getByRole('button', { name: 'Revoke' }));
    await user.click(within(row).getByRole('button', { name: 'Cancel' }));
    expect(client.revokeKey).not.toHaveBeenCalled();

    client.listKeys.mockResolvedValue([{ ...laptop, active: false, revoked_at: '2026-12-23T00:00:00Z' }]);
    await user.click(within(row).getByRole('button', { name: 'Revoke' }));
    const question = within(row).getByRole('group', { name: 'Revoke key laptop?' });
    await user.click(within(question).getByRole('button', { name: 'Confirm' }));

    expect(client.revokeKey).toHaveBeenCalledWith('k1');
    expect(await within(row).findByText('Revoked')).toBeInTheDocument();
    expect(within(row).queryByRole('button', { name: 'Revoke' })).not.toBeInTheDocument();
  });

  it('edits limits and archives the team', async () => {
    const client = teamClient();
    client.updateTeam.mockResolvedValue({ ...team, budget_micros: 500_000_000 });
    client.archiveTeam.mockResolvedValue({ ...team, archived_at: '2026-12-23T00:00:00Z' });
    renderAt('/teams/t1', client);
    const user = userEvent.setup();

    await user.click(await screen.findByRole('button', { name: 'Edit limits' }));
    const form = screen.getByRole('form', { name: 'Edit team' });
    expect(within(form).getByLabelText('Slug')).toBeDisabled();
    const budget = within(form).getByLabelText('Monthly budget (USD)');
    expect(budget).toHaveValue('300');
    await user.clear(budget);
    await user.type(budget, '500');
    client.getTeam.mockResolvedValue({ ...team, budget_micros: 500_000_000 });
    await user.click(within(form).getByRole('button', { name: 'Save' }));
    expect(client.updateTeam).toHaveBeenCalledWith('t1', { rps: 20, burst: 40, budget_micros: 500_000_000 });
    expect(await screen.findByText('$500.00')).toBeInTheDocument();
    expect(screen.getByText('$75.00 (15%)')).toBeInTheDocument();

    client.getTeam.mockResolvedValue({ ...team, archived_at: '2026-12-23T00:00:00Z' });
    await user.click(screen.getByRole('button', { name: 'Archive team' }));
    await user.click(screen.getByRole('button', { name: 'Confirm' }));
    expect(client.archiveTeam).toHaveBeenCalledWith('t1');
    expect(await screen.findByText('Archived')).toBeInTheDocument();
    expect(screen.queryByRole('form', { name: 'Issue key' })).not.toBeInTheDocument();
  });

  it('shows an unknown team', async () => {
    const client = fakeClient();
    client.getTeam.mockRejectedValue(new ApiError(404, 'not_found', 'team not found'));
    client.monthToDate.mockRejectedValue(new ApiError(404, 'not_found', 'team not found'));
    client.listKeys.mockResolvedValue([]);
    client.keysLastUsed.mockResolvedValue([]);
    renderAt('/teams/missing', client);

    expect(await screen.findByRole('alert')).toHaveTextContent('team not found');
  });
});
