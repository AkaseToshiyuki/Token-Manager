import { cleanup, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import App from './App';
import { pageHref, resolvePage } from './navigation';

const ownerSession = {
  authenticated: true,
  user: {
    id: 'admin-1',
    username: 'owner',
    display_name: 'Local Owner',
    role: 'owner',
  },
};

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function requestURL(input: RequestInfo | URL): string {
  return typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
}

describe('navigation', () => {
  it('resolves authentication and dashboard hash routes', () => {
    expect(resolvePage('#/setup')).toBe('setup');
    expect(resolvePage('#/login')).toBe('login');
    expect(resolvePage('#/backends?filter=healthy')).toBe('backends');
    expect(resolvePage('#/not-a-page')).toBe('overview');
    expect(resolvePage('')).toBe('overview');
  });

  it('builds stable hash links for an embedded SPA', () => {
    expect(pageHref('overview')).toBe('#/overview');
    expect(pageHref('settings')).toBe('#/settings');
  });
});

describe('admin authentication flow', () => {
  beforeEach(() => {
    window.history.replaceState(null, '', '#/overview');
    window.localStorage.clear();
    document.cookie = 'tm_admin_csrf=; Max-Age=0; Path=/';
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('returns to login and clears a visible secret when another tab ends the session', async () => {
    window.history.replaceState(null, '', '#/keys');
    document.cookie = 'tm_admin_csrf=synthetic-csrf; Path=/';
    let expired = false;
    const raw = `tm_live_${'S'.repeat(16)}.${'T'.repeat(43)}`;
    const key = {
      id: 'key-1',
      name: 'Team',
      prefix: 'synthetic',
      priority: 5,
      status: 'active',
      scopes: ['openai'],
      model_grants: [],
      expires_at: null,
      limits: {
        max_concurrency: null,
        requests_per_minute: null,
        tokens_per_minute: null,
        daily_token_limit: null,
        monthly_token_limit: null,
      },
      revision: 1,
      created_at: 1,
      updated_at: 1,
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = requestURL(input);
        if (url === '/api/admin/v1/setup/status')
          return jsonResponse({ required: false, state: 'active' });
        if (url === '/api/admin/v1/auth/session')
          return expired
            ? jsonResponse({ error: { code: 'unauthorized', message: 'expired' } }, 401)
            : jsonResponse(ownerSession);
        if (url === '/api/admin/v1/api-keys') return jsonResponse({ items: [key] });
        if (url.endsWith('/reveal')) return jsonResponse({ resource: key, api_key: raw });
        if (url === '/api/admin/v1/logical-models') return jsonResponse({ items: [] });
        if (url === '/healthz') return jsonResponse({ status: 'ok' });
        throw new Error(`unexpected request: ${url}`);
      }),
    );
    render(<App />);
    const user = userEvent.setup();
    await screen.findByRole('heading', { name: 'Team' });
    await user.click(screen.getByRole('button', { name: '查看 Key' }));
    await screen.findByText(raw);
    document.cookie = 'tm_admin_csrf=; Max-Age=0; Path=/';
    expired = true;
    window.dispatchEvent(new Event('focus'));
    expect(await screen.findByRole('heading', { name: '登录 TokenManager' })).toBeTruthy();
    expect(document.body.textContent).not.toContain(raw);
    expect(window.location.hash).toBe('#/login');
  });

  it('probes setup state, initializes the Owner, and uses the returned session', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = requestURL(input);
      if (url === '/api/admin/v1/setup/status') {
        return jsonResponse({ required: true, state: 'uninitialized' });
      }
      if (url === '/api/admin/v1/setup/admin') {
        expect(init?.method).toBe('POST');
        expect(JSON.parse(String(init?.body))).toEqual({
          setup_token: 'one-time-token',
          username: 'owner',
          display_name: 'Local Owner',
          password: 'correct horse battery staple',
        });
        return jsonResponse(ownerSession, 201);
      }
      if (url === '/healthz') return jsonResponse({ status: 'ok' });
      throw new Error(`unexpected request: ${url}`);
    });
    vi.stubGlobal('fetch', fetchMock);

    render(<App />);
    const user = userEvent.setup();

    expect(screen.getByRole('status').textContent).toContain('正在确认初始化与会话状态');
    expect(await screen.findByRole('heading', { name: '创建系统唯一的初始 Owner' })).toBeTruthy();
    await waitFor(() => expect(window.location.hash).toBe('#/setup'));

    await user.type(screen.getByLabelText('一次性 setup token'), 'one-time-token');
    await user.type(screen.getByLabelText('用户名'), 'owner');
    await user.type(screen.getByLabelText('显示名称'), 'Local Owner');
    await user.type(
      screen.getByLabelText('密码', { selector: '#setup-password' }),
      'correct horse battery staple',
    );
    await user.type(screen.getByLabelText('确认密码'), 'correct horse battery staple');
    await user.click(screen.getByRole('button', { name: '创建 Owner 并进入控制台' }));

    expect(await screen.findByRole('heading', { name: '运行总览' })).toBeTruthy();
    expect(screen.getByLabelText('当前管理员').textContent).toContain(ownerSession.user.username);
    expect(screen.getByLabelText('当前管理员').textContent).not.toContain('Local Owner');
    expect(window.location.hash).toBe('#/overview');
    expect(window.localStorage.length).toBe(0);
  });

  it('routes an anonymous active system to login and submits only username and password', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = requestURL(input);
      if (url === '/api/admin/v1/setup/status') {
        return jsonResponse({ required: false, state: 'active' });
      }
      if (url === '/api/admin/v1/auth/session') {
        return jsonResponse({ error: { code: 'unauthorized', message: '需要管理员会话。' } }, 401);
      }
      if (url === '/api/admin/v1/auth/login') {
        expect(init?.method).toBe('POST');
        expect(JSON.parse(String(init?.body))).toEqual({
          username: 'owner',
          password: 'owner-password',
        });
        return jsonResponse(ownerSession);
      }
      if (url === '/healthz') return jsonResponse({ status: 'ok' });
      throw new Error(`unexpected request: ${url}`);
    });
    vi.stubGlobal('fetch', fetchMock);

    render(<App />);
    const user = userEvent.setup();

    expect(await screen.findByRole('heading', { name: '登录 TokenManager' })).toBeTruthy();
    expect(window.location.hash).toBe('#/login');
    await user.type(screen.getByLabelText('用户名'), 'owner');
    await user.type(screen.getByLabelText('密码'), 'owner-password');
    await user.click(screen.getByRole('button', { name: '登录管理控制台' }));

    expect(await screen.findByRole('heading', { name: '运行总览' })).toBeTruthy();
    expect(window.location.hash).toBe('#/overview');
    expect(window.localStorage.length).toBe(0);
  });

  it('restores an existing session and redirects authentication routes to overview', async () => {
    window.history.replaceState(null, '', '#/login');
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = requestURL(input);
      if (url === '/api/admin/v1/setup/status') {
        return jsonResponse({ required: false, state: 'active' });
      }
      if (url === '/api/admin/v1/auth/session') return jsonResponse(ownerSession);
      if (url === '/healthz') return jsonResponse({ status: 'ok' });
      throw new Error(`unexpected request: ${url}`);
    });
    vi.stubGlobal('fetch', fetchMock);

    render(<App />);

    expect(await screen.findByRole('heading', { name: '运行总览' })).toBeTruthy();
    await waitFor(() => expect(window.location.hash).toBe('#/overview'));
    const user = userEvent.setup();
    const toggle = screen.getByRole('button', { name: '切换到深色模式' });
    expect(toggle.nextElementSibling?.contains(screen.getByLabelText('自动刷新间隔'))).toBe(true);
    await user.click(toggle);
    expect(document.documentElement.dataset.theme).toBe('dark');
    expect(window.localStorage.getItem('tokenmanager.theme')).toBe('dark');
    await user.click(screen.getByRole('button', { name: '切换到浅色模式' }));
    expect(document.documentElement.dataset.theme).toBe('light');
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/admin/v1/auth/session',
      expect.objectContaining({ method: 'GET', credentials: 'same-origin' }),
    );
  });

  it('reads CSRF from the cookie when logging out and returns to login', async () => {
    document.cookie = 'tm_admin_csrf=csrf%20value; Path=/; SameSite=Strict';
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = requestURL(input);
      if (url === '/api/admin/v1/setup/status') {
        return jsonResponse({ required: false, state: 'active' });
      }
      if (url === '/api/admin/v1/auth/session') return jsonResponse(ownerSession);
      if (url === '/healthz') return jsonResponse({ status: 'ok' });
      if (url === '/api/admin/v1/auth/logout') {
        expect(init?.method).toBe('POST');
        expect(new Headers(init?.headers).get('X-CSRF-Token')).toBe('csrf%20value');
        return new Response(null, { status: 204 });
      }
      throw new Error(`unexpected request: ${url}`);
    });
    vi.stubGlobal('fetch', fetchMock);

    render(<App />);
    const user = userEvent.setup();

    expect(await screen.findByRole('heading', { name: '运行总览' })).toBeTruthy();
    await user.click(screen.getByRole('button', { name: '退出' }));

    expect(await screen.findByRole('heading', { name: '登录 TokenManager' })).toBeTruthy();
    expect(screen.getByRole('status').textContent).toContain('已退出登录');
    expect(window.location.hash).toBe('#/login');
  });

  it('shows a retryable startup error using the structured API message', async () => {
    // 品牌版本号挂载时请求 server-info；mock 按路由应答，setup/status
    // 第一次 503、重试成功。
    let setupStatusCalls = 0;
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = requestURL(input);
      if (url === '/api/admin/v1/server-info') return jsonResponse({ version: '0.2.6' });
      if (url === '/api/admin/v1/setup/status') {
        setupStatusCalls += 1;
        if (setupStatusCalls === 1)
          return jsonResponse(
            { error: { code: 'store_unavailable', message: '数据库暂不可用。' } },
            503,
          );
        return jsonResponse({ required: true, state: 'uninitialized' });
      }
      throw new Error(`unexpected request: ${url}`);
    });
    vi.stubGlobal('fetch', fetchMock);

    render(<App />);
    const user = userEvent.setup();

    expect(await screen.findByRole('heading', { name: '无法确认系统状态' })).toBeTruthy();
    expect(screen.getByRole('alert').textContent).toContain('数据库暂不可用。');
    await user.click(screen.getByRole('button', { name: '重新检测' }));
    expect(await screen.findByRole('heading', { name: '创建系统唯一的初始 Owner' })).toBeTruthy();
  });

  it('shows the server-reported version and falls back to the build version', async () => {
    document.cookie = 'tm_admin_csrf=synthetic-csrf; Path=/';
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = requestURL(input);
        if (url === '/api/admin/v1/server-info') return jsonResponse({ version: '9.9.9-server' });
        if (url === '/api/admin/v1/setup/status')
          return jsonResponse({ required: false, state: 'active' });
        if (url === '/api/admin/v1/auth/session') return jsonResponse(ownerSession);
        if (url === '/api/admin/v1/logical-models') return jsonResponse({ items: [] });
        if (url === '/api/admin/v1/api-keys') return jsonResponse({ items: [] });
        if (url === '/healthz') return jsonResponse({ status: 'ok' });
        throw new Error(`unexpected request: ${url}`);
      }),
    );
    render(<App />);
    // 数据源已统一到后端：侧栏角标显示 server-info 返回的版本。
    expect(await screen.findByText('v9.9.9-server')).toBeTruthy();
  });
});
