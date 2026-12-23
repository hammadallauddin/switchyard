import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';
import { ApiError } from '../api/client';
import { fakeClient, renderAt } from '../test/render';

const support = {
  id: 't1',
  slug: 'support',
  name: 'Support',
  rps: 20,
  burst: 40,
  budget_micros: 300_000_000,
};
const research = { id: 't2', slug: 'research', name: 'Research', rps: 5, burst: 10, budget_micros: 0 };

describe('TeamsPage', () => {
  it('lists teams with budget in dollars', async () => {
    const client = fakeClient();
    client.listTeams.mockResolvedValue([support, { ...research, archived_at: '2026-12-01T00:00:00Z' }]);
    renderAt('/teams', client);

    const row = (await screen.findByRole('link', { name: 'Support' })).closest('tr');
    expect(row).not.toBeNull();
    expect(within(row as HTMLElement).getByText('$300.00')).toBeInTheDocument();
    expect(within(row as HTMLElement).getByText('20/s, burst 40')).toBeInTheDocument();
    const archived = screen.getByRole('link', { name: 'Research' }).closest('tr') as HTMLElement;
    expect(within(archived).getByText('No budget')).toBeInTheDocument();
    expect(within(archived).getByText('Archived')).toBeInTheDocument();
  });

  it('creates a team and refreshes', async () => {
    const client = fakeClient();
    client.listTeams.mockResolvedValueOnce([]).mockResolvedValue([support]);
    client.createTeam.mockResolvedValue(support);
    renderAt('/teams', client);
    const user = userEvent.setup();

    expect(await screen.findByText('No teams yet.')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'New team' }));
    const form = screen.getByRole('form', { name: 'New team' });
    await user.type(within(form).getByLabelText('Slug'), 'support');
    await user.type(within(form).getByLabelText('Name'), 'Support');
    await user.clear(within(form).getByLabelText('Monthly budget (USD)'));
    await user.type(within(form).getByLabelText('Monthly budget (USD)'), '300');
    await user.click(within(form).getByRole('button', { name: 'Create team' }));

    expect(await screen.findByRole('link', { name: 'Support' })).toBeInTheDocument();
    expect(client.createTeam).toHaveBeenCalledWith({
      slug: 'support',
      name: 'Support',
      rps: 10,
      burst: 20,
      budget_micros: 300_000_000,
    });
    expect(screen.queryByRole('form', { name: 'New team' })).not.toBeInTheDocument();
  });

  it('shows field error from 400', async () => {
    const client = fakeClient();
    client.listTeams.mockResolvedValue([]);
    client.createTeam.mockRejectedValue(
      new ApiError(
        400,
        'invalid_request',
        'create team: slug: must be 3-40 characters\nburst: must be at least rps',
      ),
    );
    renderAt('/teams', client);
    const user = userEvent.setup();

    await user.click(await screen.findByRole('button', { name: 'New team' }));
    const form = screen.getByRole('form', { name: 'New team' });
    await user.type(within(form).getByLabelText('Slug'), 'X');
    await user.type(within(form).getByLabelText('Name'), 'Support');
    await user.click(within(form).getByRole('button', { name: 'Create team' }));

    expect(await within(form).findByText('must be 3-40 characters')).toBeInTheDocument();
    expect(within(form).getByLabelText('Slug')).toHaveAttribute('aria-invalid', 'true');
    expect(within(form).getByText('must be at least rps')).toBeInTheDocument();
  });

  it('checks the budget before sending it', async () => {
    const client = fakeClient();
    client.listTeams.mockResolvedValue([]);
    renderAt('/teams', client);
    const user = userEvent.setup();

    await user.click(await screen.findByRole('button', { name: 'New team' }));
    const form = screen.getByRole('form', { name: 'New team' });
    await user.type(within(form).getByLabelText('Slug'), 'support');
    await user.type(within(form).getByLabelText('Name'), 'Support');
    await user.clear(within(form).getByLabelText('Monthly budget (USD)'));
    await user.type(within(form).getByLabelText('Monthly budget (USD)'), 'lots');
    await user.click(within(form).getByRole('button', { name: 'Create team' }));

    expect(within(form).getByText(/Enter an amount in dollars/)).toBeInTheDocument();
    expect(client.createTeam).not.toHaveBeenCalled();
    await user.click(within(form).getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByRole('form', { name: 'New team' })).not.toBeInTheDocument();
  });

  it('shows a conflict that is not about one field', async () => {
    const client = fakeClient();
    client.listTeams.mockResolvedValue([]);
    client.createTeam.mockRejectedValue(new ApiError(409, 'conflict', 'slug is already taken'));
    renderAt('/teams', client);
    const user = userEvent.setup();

    await user.click(await screen.findByRole('button', { name: 'New team' }));
    const form = screen.getByRole('form', { name: 'New team' });
    await user.type(within(form).getByLabelText('Slug'), 'support');
    await user.type(within(form).getByLabelText('Name'), 'Support');
    await user.click(within(form).getByRole('button', { name: 'Create team' }));

    expect(await within(form).findByRole('alert')).toHaveTextContent('slug is already taken');
  });
});
