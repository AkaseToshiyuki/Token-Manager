import { afterEach, expect, it, vi } from 'vitest';
import {
  getAdminSession,
  listAPIKeys,
  loginAdmin,
  logoutAdmin,
  onAdminSessionEnd,
} from './adminApi';

const session = {
  authenticated: true,
  user: { id: 'owner-1', username: 'owner', display_name: 'Owner', role: 'owner' },
};
const response = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });

afterEach(() => {
  document.cookie = 'tm_admin_csrf=; Max-Age=0; Path=/';
});

it('discards old successful data after a new session is established', async () => {
  let finish!: (response: Response) => void;
  const old = listAPIKeys(
    () =>
      new Promise<Response>((resolve) => {
        finish = resolve;
      }),
  );
  await loginAdmin({ username: 'owner', password: 'synthetic-password' }, async () =>
    response(session),
  );
  finish(response({ items: [] }));
  await expect(old).rejects.toMatchObject({ code: 'session_changed' });
});

it('does not let a late old 401 end a newly established session', async () => {
  const ended = vi.fn();
  const unsubscribe = onAdminSessionEnd(ended);
  try {
    let finish!: (response: Response) => void;
    const old = getAdminSession(
      () =>
        new Promise<Response>((resolve) => {
          finish = resolve;
        }),
    );
    await loginAdmin({ username: 'owner', password: 'synthetic-password' }, async () =>
      response(session),
    );
    finish(response({ error: { code: 'unauthorized', message: 'old session' } }, 401));
    await expect(old).rejects.toMatchObject({ code: 'session_changed' });
    expect(ended).not.toHaveBeenCalled();
  } finally {
    unsubscribe();
  }
});

it('treats a missing cookie and already-expired session as a completed logout', async () => {
  const fetcher = vi.fn(async (input: RequestInfo | URL) => {
    expect(input).toBe('/api/admin/v1/auth/session');
    return response({ error: { code: 'unauthorized', message: 'expired' } }, 401);
  });
  const ended = vi.fn();
  const unsubscribe = onAdminSessionEnd(ended);
  try {
    await expect(logoutAdmin(fetcher)).resolves.toBeUndefined();
    expect(fetcher).toHaveBeenCalledTimes(1);
    expect(fetcher.mock.calls[0][0]).toBe('/api/admin/v1/auth/session');
    expect(ended).toHaveBeenCalledWith('expired');
  } finally {
    unsubscribe();
  }
});

it('does not pretend an active session lacking CSRF was revoked', async () => {
  const fetcher = vi.fn(async (input: RequestInfo | URL) => {
    expect(input).toBe('/api/admin/v1/auth/session');
    return response(session);
  });
  await expect(logoutAdmin(fetcher)).rejects.toMatchObject({ code: 'missing_csrf' });
  expect(fetcher).toHaveBeenCalledTimes(1);
  expect(fetcher.mock.calls[0][0]).toBe('/api/admin/v1/auth/session');
});

it('reads legacy int64 limits exactly and rejects rounded JSON numbers', async () => {
  const key = {
    id: 'legacy',
    name: 'Legacy',
    prefix: 'tm_live_test…',
    priority: 3,
    status: 'active',
    scopes: ['openai'],
    model_grants: [],
    expires_at: null,
    limits: {
      max_concurrency: 1,
      requests_per_minute: null,
      tokens_per_minute: null,
      daily_token_limit: Number.MAX_SAFE_INTEGER,
      monthly_token_limit: '9223372036854775807',
    },
    revision: 1,
    created_at: 1,
    updated_at: 1,
  };
  const [parsed] = await listAPIKeys(async () => response({ items: [key] }));
  expect(parsed.limits.monthly_token_limit).toBe('9223372036854775807');
  await expect(
    listAPIKeys(async () =>
      response({
        items: [
          { ...key, limits: { ...key.limits, monthly_token_limit: Number.MAX_SAFE_INTEGER + 1 } },
        ],
      }),
    ),
  ).rejects.toBeTruthy();
});
