import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';
import { tokenKey, useSession } from './session';
import { SessionProvider } from './SessionProvider';
import { TokenGate } from './TokenGate';

function SignedIn() {
  const { signOut } = useSession();
  return (
    <button type="button" onClick={signOut}>
      signed in
    </button>
  );
}

function renderGate() {
  return render(
    <SessionProvider>
      <TokenGate>
        <SignedIn />
      </TokenGate>
    </SessionProvider>,
  );
}

function answer(status: number, body: unknown) {
  return vi
    .spyOn(globalThis, 'fetch')
    .mockResolvedValue(
      new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } }),
    );
}

describe('TokenGate', () => {
  it('keeps an accepted token in this tab', async () => {
    const fetch = answer(200, { data: [] });
    renderGate();
    const user = userEvent.setup();

    await user.type(screen.getByLabelText('Admin token'), ' good-token ');
    await user.click(screen.getByRole('button', { name: 'Sign in' }));

    expect(await screen.findByRole('button', { name: 'signed in' })).toBeInTheDocument();
    expect(sessionStorage.getItem(tokenKey)).toBe('good-token');
    expect(new Headers(fetch.mock.calls[0]?.[1]?.headers).get('Authorization')).toBe('Bearer good-token');

    await user.click(screen.getByRole('button', { name: 'signed in' }));
    expect(screen.getByLabelText('Admin token')).toBeInTheDocument();
    expect(sessionStorage.getItem(tokenKey)).toBeNull();
  });

  it('refuses a token the API rejects', async () => {
    answer(401, { error: { code: 'unauthorized', message: 'invalid admin token' } });
    renderGate();
    const user = userEvent.setup();

    await user.type(screen.getByLabelText('Admin token'), 'wrong');
    await user.click(screen.getByRole('button', { name: 'Sign in' }));

    expect(await screen.findByRole('alert')).toHaveTextContent('That token was not accepted.');
    expect(sessionStorage.getItem(tokenKey)).toBeNull();
  });

  it('says when the API cannot be reached, and skips the check for an empty token', async () => {
    const fetch = vi.spyOn(globalThis, 'fetch').mockRejectedValue(new TypeError('offline'));
    renderGate();
    const user = userEvent.setup();

    await user.click(screen.getByRole('button', { name: 'Sign in' }));
    expect(fetch).not.toHaveBeenCalled();
    await user.type(screen.getByLabelText('Admin token'), 'token');
    await user.click(screen.getByRole('button', { name: 'Sign in' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('could not be reached');
  });

  it('starts signed in when the tab already holds a token', () => {
    sessionStorage.setItem(tokenKey, 'kept');
    renderGate();
    expect(screen.getByRole('button', { name: 'signed in' })).toBeInTheDocument();
  });
});
