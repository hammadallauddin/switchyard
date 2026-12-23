import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';
import { ApiError } from '../api/client';
import { fakeClient, renderAt } from '../test/render';

describe('AppShell', () => {
  it('navigates and signs out', async () => {
    const client = fakeClient();
    client.listTeams.mockResolvedValue([]);
    const signOut = vi.fn();
    renderAt('/', client, signOut);
    const user = userEvent.setup();

    const nav = await screen.findByRole('navigation', { name: 'Main' });
    expect(nav).toHaveTextContent('Overview');
    await user.click(screen.getByRole('link', { name: 'Teams' }));
    expect(screen.getByRole('link', { name: 'Teams' })).toHaveClass('font-medium');
    await user.click(screen.getByRole('button', { name: 'Sign out' }));
    expect(signOut).toHaveBeenCalledOnce();
  });

  it('signs out when the API stops accepting the token', async () => {
    const client = fakeClient();
    client.listTeams.mockRejectedValue(new ApiError(401, 'unauthorized', 'invalid admin token'));
    const signOut = vi.fn();
    renderAt('/teams', client, signOut);

    expect(await screen.findByRole('alert')).toHaveTextContent('invalid admin token');
    expect(signOut).toHaveBeenCalledOnce();
  });
});
