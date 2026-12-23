import { screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { fakeClient, renderAt } from '../test/render';

describe('OverviewPage', () => {
  it('flags teams over 80%', async () => {
    const client = fakeClient();
    client.listTeams.mockResolvedValue([
      { id: 't1', name: 'Support', budget_micros: 100_000_000 },
      { id: 't2', name: 'Research', budget_micros: 100_000_000 },
      { id: 't3', name: 'Sales', budget_micros: 50_000_000 },
      { id: 't4', name: 'Labs', budget_micros: 0 },
      { id: 't5', name: 'Old', budget_micros: 10, archived_at: '2026-11-01T00:00:00Z' },
    ]);
    client.spendReport.mockResolvedValue({
      group_by: 'team',
      data: [
        {
          group: 't1',
          cost_micros: 85_000_000,
          requests: 1000,
          prompt_tokens: 9000,
          completion_tokens: 1000,
        },
        { group: 't2', cost_micros: 40_000_000, requests: 500, prompt_tokens: 4000, completion_tokens: 500 },
        { group: 't3', cost_micros: 60_000_000, requests: 10, prompt_tokens: 100, completion_tokens: 0 },
      ],
    });
    renderAt('/', client);

    const row = async (name: string) =>
      (await screen.findByRole('link', { name })).closest('tr') as HTMLElement;
    expect(within(await row('Support')).getByText('Over 80%')).toBeInTheDocument();
    expect(within(await row('Support')).getByText('85%')).toBeInTheDocument();
    expect(within(await row('Research')).queryByText(/Over/)).not.toBeInTheDocument();
    expect(within(await row('Sales')).getByText('Over budget')).toBeInTheDocument();
    expect(within(await row('Labs')).getByText('No budget')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Old' })).not.toBeInTheDocument();
    expect(screen.getByText('$185.00')).toBeInTheDocument();
    expect(screen.getByText('1,510')).toBeInTheDocument();
    expect(screen.getByText('14,600')).toBeInTheDocument();
    expect(client.spendReport).toHaveBeenCalledWith(
      expect.stringMatching(/^\d{4}-\d{2}-01$/),
      expect.stringMatching(/^\d{4}-\d{2}-\d{2}$/),
      'team',
    );
  });

  it('says when there are no active teams', async () => {
    const client = fakeClient();
    client.listTeams.mockResolvedValue([]);
    client.spendReport.mockResolvedValue({ data: [] });
    renderAt('/', client);

    expect(await screen.findByText('No active teams.')).toBeInTheDocument();
    expect(screen.getByText('$0.00')).toBeInTheDocument();
  });
});
