import { fireEvent, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';
import { ApiError } from '../api/client';
import { fakeClient, renderAt } from '../test/render';

function reportClient() {
  const client = fakeClient();
  client.listTeams.mockResolvedValue([{ id: 't1', name: 'Support' }]);
  client.spendReport.mockImplementation((from, to, groupBy) =>
    Promise.resolve({
      from,
      to,
      group_by: groupBy,
      data:
        groupBy === 'model'
          ? [
              {
                group: 'gemini-3.5-flash-lite',
                requests: 3,
                prompt_tokens: 30,
                completion_tokens: 6,
                cost_micros: 1500,
              },
              {
                group: 'gemini-3.6-flash',
                requests: 1,
                prompt_tokens: 10,
                completion_tokens: 2,
                cost_micros: 2500,
              },
            ]
          : [
              { group: 't1', requests: 3, prompt_tokens: 30, completion_tokens: 6, cost_micros: 1500 },
              { group: 't9', requests: 1, prompt_tokens: 10, completion_tokens: 2, cost_micros: 2500 },
            ],
    }),
  );
  return client;
}

describe('ReportsPage', () => {
  it('shows team names', async () => {
    renderAt('/reports', reportClient());

    expect(await screen.findByText('Support')).toBeInTheDocument();
    expect(screen.getByText('t9')).toBeInTheDocument();
    expect(screen.getByRole('columnheader', { name: 'Team' })).toBeInTheDocument();
  });

  it('regroups by model', async () => {
    const client = reportClient();
    renderAt('/reports', client);
    const user = userEvent.setup();

    await screen.findByText('Support');
    await user.selectOptions(screen.getByLabelText('Group by'), 'model');

    expect(await screen.findByText('gemini-3.6-flash')).toBeInTheDocument();
    expect(screen.getByRole('columnheader', { name: 'Model' })).toBeInTheDocument();
    expect(client.spendReport).toHaveBeenLastCalledWith(expect.any(String), expect.any(String), 'model');
  });

  it('shows total row', async () => {
    renderAt('/reports', reportClient());

    await screen.findByText('Support');
    const total = screen.getByText('Total').closest('tr') as HTMLElement;
    expect(within(total).getByText('4')).toBeInTheDocument();
    expect(within(total).getByText('40')).toBeInTheDocument();
    expect(within(total).getByText('8')).toBeInTheDocument();
    expect(within(total).getByText('$0.00')).toBeInTheDocument();
  });

  it('asks again for a new period and shows the API refusing it', async () => {
    const client = reportClient();
    renderAt('/reports', client);
    await screen.findByText('Support');

    client.spendReport.mockRejectedValue(
      new ApiError(400, 'invalid_request', 'period is longer than 366 days'),
    );
    fireEvent.change(screen.getByLabelText('From'), { target: { value: '2024-01-01' } });
    fireEvent.change(screen.getByLabelText('To'), { target: { value: '2026-12-31' } });

    expect(await screen.findByRole('alert')).toHaveTextContent('period is longer than 366 days');
    expect(client.spendReport).toHaveBeenLastCalledWith('2024-01-01', '2026-12-31', 'team');
  });

  it('says when nothing was used', async () => {
    const client = fakeClient();
    client.listTeams.mockResolvedValue([]);
    client.spendReport.mockResolvedValue({ data: [] });
    renderAt('/reports', client);

    expect(await screen.findByText('No usage in this period.')).toBeInTheDocument();
    expect(screen.queryByText('Total')).not.toBeInTheDocument();
  });
});
