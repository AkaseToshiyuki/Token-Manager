import { act, cleanup, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import APIKeysPage, { SecretDialog } from './APIKeysPage';
import InferenceAddresses from './InferenceAddresses';

const initialRaw = `tm_live_AbCdEfGhIjKlMnOp.${'A'.repeat(43)}`;
const rotatedRaw = `xulabtokenplan_${'A'.repeat(20)}_${'B'.repeat(52)}`;

function resource(overrides: Record<string, unknown> = {}) {
  return {
    id: 'key-1',
    name: 'Team Agent',
    prefix: 'tm_live_AbCdEf…',
    priority: 3,
    status: 'active',
    scopes: ['openai'],
    model_grants: [],
    expires_at: null,
    limits: {
      max_concurrency: 4,
      requests_per_minute: null,
      tokens_per_minute: null,
      daily_token_limit: null,
      monthly_token_limit: null,
    },
    revision: 1,
    created_at: 1_725_000_000_000,
    updated_at: 1_725_000_000_000,
    ...overrides,
  };
}

function logicalModel() {
  return {
    id: 'logical-1',
    name: 'chat/default',
    description: 'Default agent route',
    enabled: true,
    revision: 1,
    targets: [
      {
        physical_model_id: 'physical-1',
        backend_id: 'backend-1',
        backend_name: 'Local vLLM',
        upstream_model_id: 'Qwen2.5-7B-Instruct',
        availability: 'available',
        enabled: true,
        weight: 100,
        max_concurrency: 2,
        created_at: 1_725_000_000_000,
        updated_at: 1_725_000_000_000,
      },
    ],
    created_at: 1_725_000_000_000,
    updated_at: 1_725_000_000_000,
  };
}

function response(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json', 'Cache-Control': 'no-store' },
  });
}

function requestURL(input: RequestInfo | URL): string {
  return typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
}

describe('API Key management page', () => {
  it('copies the listener-specific base without credentials and selects it when clipboard access fails', async () => {
    const user = userEvent.setup();
    const write = vi.spyOn(navigator.clipboard, 'writeText').mockResolvedValue(undefined);
    render(
      <InferenceAddresses
        listeners={{
          openai: { host: '127.0.0.1', port: 9091 },
          claude: { host: '::1', port: 9092 },
        }}
      />,
    );
    await user.click(screen.getByRole('button', { name: '复制 OpenAI Base URL' }));
    expect(write).toHaveBeenLastCalledWith('http://127.0.0.1:9091/v1');
    expect(screen.getByText('已复制')).toBeTruthy();
    write.mockRejectedValueOnce(new Error('denied'));
    await user.click(screen.getByRole('button', { name: '复制 Claude Base URL' }));
    expect(write).toHaveBeenLastCalledWith('http://[::1]:9092');
    expect(window.getSelection()?.toString()).toBe('http://[::1]:9092');
    expect(screen.getByText('请手动复制')).toBeTruthy();
  });

  it('shows the gateway loopback address literally without contacting inference', () => {
    const fetcher = vi.fn();
    vi.stubGlobal('fetch', fetcher);
    render(
      <InferenceAddresses
        listeners={{ openai: { host: '127.0.0.1', port: 9091 }, claude: null }}
      />,
    );
    expect(screen.getByText('http://127.0.0.1:9091/v1')).toBeTruthy();
    expect(screen.getByText(/本机地址/)).toBeTruthy();
    expect(screen.queryByText(/未验证可达性/)).toBeNull();
    expect(fetcher).not.toHaveBeenCalled();
  });
  it('renders NULL max_concurrency as 不限 in read-only spots and empty in the form', async () => {
    const unlimitedLimits = {
      max_concurrency: null,
      requests_per_minute: null,
      tokens_per_minute: null,
      daily_token_limit: null,
      monthly_token_limit: null,
    };
    let savedMaxConcurrency: unknown = 'not-sent';
    vi.stubGlobal('fetch', async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = requestURL(input);
      if (url.endsWith('/api-keys'))
        return response({ items: [resource({ limits: unlimitedLimits })] });
      if (url.endsWith('/logical-models')) return response({ items: [logicalModel()] });
      if (url.endsWith('/key-activity')) return response({ items: [] });
      if (url.endsWith('/inference-listeners')) return response({ openai: null, claude: null });
      if (url.endsWith('/key-1') && init?.method === 'PATCH') {
        savedMaxConcurrency = JSON.parse(String(init.body)).limits.max_concurrency;
        return response(resource({ revision: 2, limits: unlimitedLimits }));
      }
      return response({ items: [] });
    });
    const user = userEvent.setup();
    render(<APIKeysPage />);
    // 卡片视图：NULL 并发上限显示「不限」而非 0。
    expect(await screen.findByText('不限')).toBeTruthy();
    expect(screen.queryByText('最大并发0')).toBeNull();
    // 列表视图同样显示「不限」。
    await user.click(screen.getByRole('button', { name: '列表' }));
    expect(screen.getByRole('table').textContent).toContain('不限');
    // 编辑表单：NULL 显示空字符串而不是 0；不改动直接保存回写 null。
    await user.click(screen.getByRole('button', { name: '编辑 Team Agent' }));
    const input = screen.getByLabelText('最大并发') as HTMLInputElement;
    expect(input.value).toBe('');
    await user.click(screen.getByRole('button', { name: '保存策略' }));
    await waitFor(() => expect(savedMaxConcurrency).toBe(null));
  });

  it('loads an older null-grant key and edits it without implicitly granting a model', async () => {
    let saved: unknown;
    vi.stubGlobal('fetch', async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = requestURL(input);
      if (url.endsWith('/api-keys')) return response({ items: [resource({ model_grants: null })] });
      if (url.endsWith('/logical-models')) return response({ items: [logicalModel()] });
      if (url.endsWith('/key-1') && init?.method === 'PATCH') {
        saved = JSON.parse(String(init.body)).model_grants;
        return response(resource({ revision: 2, model_grants: saved }));
      }
      return response({ items: [] });
    });
    const user = userEvent.setup();
    render(<APIKeysPage />);
    await user.click(await screen.findByRole('button', { name: '编辑 Team Agent' }));
    const model = screen.getByRole('checkbox', { name: /chat\/default/ }) as HTMLInputElement;
    expect(model.checked).toBe(false);
    await user.click(model);
    await user.click(screen.getByRole('button', { name: '保存策略' }));
    await waitFor(() => expect(saved).toEqual(['logical-1']));
    expect(await screen.findByText('r2')).toBeTruthy();
  });

  it('does not hide a loaded key or enable grant editing when the model list fails', async () => {
    vi.stubGlobal('fetch', async (input: RequestInfo | URL) => {
      const url = requestURL(input);
      if (url.endsWith('/logical-models')) return response({ items: null });
      return response({ items: url.endsWith('/api-keys') ? [resource()] : [] });
    });
    render(<APIKeysPage />);
    const edit = await screen.findByRole('button', { name: '编辑 Team Agent' });
    expect((edit as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByText(/逻辑模型列表：/)).toBeTruthy();
    expect(screen.queryByText('尚未创建 API Key')).toBeNull();
  });

  it.each([{ grants: undefined }, { grants: 'invalid' }, { grants: [42] }])(
    'rejects malformed grants without showing an empty list',
    async ({ grants }) => {
      vi.stubGlobal('fetch', async (input: RequestInfo | URL) =>
        response({
          items: requestURL(input).endsWith('/api-keys')
            ? [resource({ model_grants: grants })]
            : [],
        }),
      );
      render(<APIKeysPage />);
      expect(await screen.findByText(/未能读取 API Key 列表/)).toBeTruthy();
      expect(screen.queryByText('尚未创建 API Key')).toBeNull();
    },
  );

  beforeEach(() => {
    window.localStorage.clear();
    window.sessionStorage.clear();
    window.location.hash = '#/keys';
    document.cookie = 'tm_admin_csrf=csrf-token; Path=/; SameSite=Strict';
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
    vi.useRealTimers();
    document.cookie = 'tm_admin_csrf=; Max-Age=0; Path=/';
  });

  it('rejects blank priority, accepts explicit zero and preserves unchanged expiry precision', async () => {
    const item = resource({ priority: 5, expires_at: Date.UTC(2032, 8, 1, 9, 20, 59, 999) });
    const patches: Record<string, unknown>[] = [];
    vi.stubGlobal('fetch', async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = requestURL(input);
      if (url.endsWith('/api-keys')) return response({ items: [item] });
      if (url.endsWith('/key-1') && init?.method === 'PATCH') {
        const patch = JSON.parse(String(init.body));
        patches.push(patch);
        Object.assign(item, patch, { revision: item.revision + 1 });
        return response(item);
      }
      if (url.endsWith('/inference-listeners')) return response({ openai: null, claude: null });
      return response({ items: [] });
    });
    const user = userEvent.setup();
    render(<APIKeysPage />);
    await user.click(await screen.findByRole('button', { name: '编辑 Team Agent' }));
    const priority = screen.getByLabelText(/优先级 ·/);
    const save = screen.getByRole('button', { name: '保存策略' });
    await user.clear(priority);
    await user.click(save);
    expect(screen.getByText('优先级必须是 0–10 的整数。')).toBeTruthy();
    expect(patches).toHaveLength(0);
    await user.type(priority, '0');
    await user.click(save);
    await waitFor(() => expect(patches).toHaveLength(1));
    expect(patches[0].priority).toBe(0);
    expect(patches[0]).not.toHaveProperty('expires_at');
    expect(item.expires_at).toBe(Date.UTC(2032, 8, 1, 9, 20, 59, 999));
    await user.click(screen.getByRole('button', { name: '编辑 Team Agent' }));
    await user.clear(screen.getByLabelText('过期时间'));
    await user.click(screen.getByRole('button', { name: '保存策略' }));
    await waitFor(() => expect(patches[1]).toMatchObject({ expires_at: null }));
  });

  it('keeps the same rolling totals, controls and billing destination in both views', async () => {
    localStorage.removeItem('tokenmanager.keyView');
    vi.stubGlobal('fetch', async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.endsWith('/api-keys')) return response({ items: [resource()] });
      if (url.endsWith('/key-activity'))
        return response({
          items: [{ id: 'key-1', last_active_at: 1700000000000, requests: 47, tokens: 9182 }],
        });
      if (url.endsWith('/inference-listeners')) return response({ openai: null, claude: null });
      return response({ items: [] });
    });
    const user = userEvent.setup();
    const view = render(<APIKeysPage />);
    expect(await screen.findByText('9,182')).toBeTruthy();
    await user.click(screen.getByRole('button', { name: '列表' }));
    expect(screen.getByRole('table').textContent).toContain('47');
    expect(screen.getByRole('link', { name: '计费明细' }).getAttribute('href')).toBe(
      '#/billing?key=key-1',
    );
    expect(screen.getByRole('button', { name: '查看 Key' })).toBeTruthy();
    view.unmount();
    render(<APIKeysPage />);
    expect(await screen.findByRole('table')).toBeTruthy();
    await user.click(screen.getByRole('button', { name: '卡片' }));
    expect(screen.queryByRole('table')).toBeNull();
  });

  it('blocks every cancel and other rotation entry while the operation is pending', async () => {
    let finish!: (response: Response) => void;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = requestURL(input);
        if (url.endsWith('/rotate'))
          return new Promise<Response>((resolve) => {
            finish = resolve;
          });
        if (url === '/api/admin/v1/api-keys')
          return response({ items: [resource(), resource({ id: 'key-2', name: 'Other' })] });
        if (url === '/api/admin/v1/logical-models') return response({ items: [] });
        throw new Error(`unexpected request: ${url}`);
      }),
    );
    render(<APIKeysPage />);
    const user = userEvent.setup();
    await screen.findByRole('heading', { name: 'Team Agent' });
    await user.click(screen.getByRole('button', { name: '轮换 Team Agent' }));
    await user.click(screen.getByRole('button', { name: '轮换并显示新 Key' }));
    const scrim = screen.getByRole('button', { name: '取消轮换' }) as HTMLButtonElement;
    expect(scrim.disabled).toBe(true);
    expect((screen.getByRole('button', { name: '轮换 Other' }) as HTMLButtonElement).disabled).toBe(
      true,
    );
    await user.click(scrim);
    expect(screen.getByRole('dialog')).toBeTruthy();
    finish(response({ resource: resource({ revision: 2 }), api_key: rotatedRaw }));
    expect(await screen.findByText(rotatedRaw)).toBeTruthy();
  });

  it('refreshes a failed rotation and presents the outcome outside the closed dialog', async () => {
    let revision = 1;
    let reads = 0;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = requestURL(input);
        if (url.endsWith('/rotate')) {
          revision = 2;
          throw new Error('synthetic lost response');
        }
        if (url === '/api/admin/v1/api-keys') {
          reads += 1;
          return response({ items: [resource({ revision })] });
        }
        if (url === '/api/admin/v1/logical-models') return response({ items: [] });
        throw new Error(`unexpected request: ${url}`);
      }),
    );
    render(<APIKeysPage />);
    const user = userEvent.setup();
    await screen.findByRole('heading', { name: 'Team Agent' });
    await user.click(screen.getByRole('button', { name: '轮换 Team Agent' }));
    await user.click(screen.getByRole('button', { name: '轮换并显示新 Key' }));
    await waitFor(() => expect(reads).toBe(2));
    expect(await screen.findByRole('alert')).toBeTruthy();
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(document.body.textContent).not.toContain(rotatedRaw);
    expect(
      (screen.getByRole('button', { name: '轮换 Team Agent' }) as HTMLButtonElement).disabled,
    ).toBe(false);
  });

  it('keeps the original secret expiry when its parent rerenders', () => {
    vi.useFakeTimers();
    const close = vi.fn();
    const expiresAt = Date.now() + 60_000;
    const { rerender } = render(
      <SecretDialog title="Synthetic" value={initialRaw} expiresAt={expiresAt} onClose={close} />,
    );
    act(() => vi.advanceTimersByTime(50_000));
    rerender(
      <SecretDialog
        title="Synthetic"
        value={initialRaw}
        expiresAt={expiresAt}
        onClose={() => close()}
      />,
    );
    act(() => vi.advanceTimersByTime(9_999));
    expect(close).not.toHaveBeenCalled();
    act(() => vi.advanceTimersByTime(1));
    expect(close).toHaveBeenCalledTimes(1);
  });

  it('requires an explicit overlap value and still accepts zero', async () => {
    const overlaps: number[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = requestURL(input);
        if (url.endsWith('/rotate')) {
          overlaps.push(JSON.parse(String(init?.body)).overlap_seconds);
          return response({ resource: resource({ revision: 2 }), api_key: rotatedRaw });
        }
        if (url === '/api/admin/v1/api-keys') return response({ items: [resource()] });
        if (url === '/api/admin/v1/logical-models') return response({ items: [] });
        throw new Error(`unexpected request: ${url}`);
      }),
    );
    render(<APIKeysPage />);
    const user = userEvent.setup();
    await screen.findByRole('heading', { name: 'Team Agent' });
    await user.click(screen.getByRole('button', { name: '轮换 Team Agent' }));
    await user.clear(screen.getByLabelText('旧 Key 重叠秒数'));
    await user.click(screen.getByRole('button', { name: '轮换并显示新 Key' }));
    expect(screen.getByRole('alert').textContent).toContain('重叠时间必须');
    expect(overlaps).toHaveLength(0);
    await user.type(screen.getByLabelText('旧 Key 重叠秒数'), '0');
    await user.click(screen.getByRole('button', { name: '轮换并显示新 Key' }));
    await waitFor(() => expect(overlaps).toEqual([0]));
    expect(await screen.findByText(rotatedRaw)).toBeTruthy();
  });

  it('reveals only after an explicit CSRF-protected action and clears the DOM on close', async () => {
    const requests: Array<{ url: string; init?: RequestInit }> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = requestURL(input);
      requests.push({ url, init });
      if (url === '/api/admin/v1/api-keys' && init?.method === 'GET') {
        return response({ items: [resource()] });
      }
      if (url === '/api/admin/v1/logical-models') return response({ items: [] });
      if (url === '/api/admin/v1/api-keys/key-1/reveal') {
        return response({ resource: resource(), api_key: initialRaw });
      }
      if (url === '/api/admin/v1/inference-listeners')
        return response({
          openai: { host: '', port: 19091 },
          claude: { host: '::1', port: 19092 },
        });
      throw new Error(`unexpected request: ${url}`);
    });
    vi.stubGlobal('fetch', fetchMock);

    render(<APIKeysPage />);
    const user = userEvent.setup();
    expect(await screen.findByRole('heading', { name: 'Team Agent' })).toBeTruthy();
    expect(document.body.textContent).not.toContain(initialRaw);

    await user.click(screen.getByRole('button', { name: '查看 Key' }));
    const dialog = await screen.findByRole('dialog');
    expect(dialog.textContent).toContain(
      'http://' + window.location.hostname + ':19091/v1/chat/completions',
    );
    expect(dialog.textContent).toContain('http://[::1]:19092/v1/messages');
    expect(dialog.textContent).toContain('Base URL');
    expect(dialog.textContent).toContain('本机地址');
    expect(dialog.textContent).toContain('POST');
    expect(dialog.textContent).toContain('此 Key 已开通');
    expect(dialog.textContent).toContain('此 Key 未开通');
    expect(await screen.findByText(initialRaw)).toBeTruthy();
    const revealRequest = requests[requests.length - 1];
    expect(revealRequest?.url).toBe('/api/admin/v1/api-keys/key-1/reveal');
    expect(revealRequest?.init?.method).toBe('POST');
    expect(new Headers(revealRequest?.init?.headers).get('X-CSRF-Token')).toBe('csrf-token');
    expect(revealRequest?.init?.body).toBe('{}');
    expect(window.localStorage.length).toBe(0);
    expect(window.sessionStorage.length).toBe(0);
    expect(window.location.href).not.toContain(initialRaw);

    await user.click(screen.getByRole('button', { name: '关闭并清除' }));
    expect(screen.queryByText(initialRaw)).toBeNull();
    expect(document.body.textContent).not.toContain(initialRaw);
  });

  it('creates, rotates, and revokes without persisting either returned secret', async () => {
    let items: unknown[] = [];
    const requests: Array<{ url: string; init?: RequestInit }> = [];
    vi.spyOn(window, 'confirm').mockReturnValue(true);
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = requestURL(input);
      requests.push({ url, init });
      if (url === '/api/admin/v1/api-keys' && init?.method === 'GET') return response({ items });
      if (url === '/api/admin/v1/logical-models') {
        return response({ items: [logicalModel()] });
      }
      if (url === '/api/admin/v1/api-keys' && init?.method === 'POST') {
        items = [resource()];
        return response({ resource: resource(), api_key: initialRaw }, 201);
      }
      if (url === '/api/admin/v1/api-keys/key-1/rotate') {
        items = [resource({ revision: 2 })];
        return response({ resource: resource({ revision: 2 }), api_key: rotatedRaw });
      }
      if (url === '/api/admin/v1/api-keys/key-1' && init?.method === 'DELETE') {
        items = [];
        return new Response(null, { status: 204 });
      }
      throw new Error(`unexpected request: ${url}`);
    });
    vi.stubGlobal('fetch', fetchMock);

    render(<APIKeysPage />);
    const user = userEvent.setup();
    await screen.findByText('尚未创建 API Key');
    await user.click(screen.getByRole('button', { name: '创建 API Key' }));
    await user.type(screen.getByLabelText('名称'), 'Team Agent');
    await user.click(screen.getByRole('checkbox', { name: /chat\/default/ }));
    await user.click(screen.getByRole('button', { name: '创建并显示 Key' }));
    expect(await screen.findByText(initialRaw)).toBeTruthy();

    const createRequest = requests.find(
      (request) => request.url === '/api/admin/v1/api-keys' && request.init?.method === 'POST',
    );
    expect(JSON.parse(String(createRequest?.init?.body))).toEqual({
      name: 'Team Agent',
      priority: 5,
      scopes: ['openai'],
      model_grants: ['logical-1'],
      expires_at: null,
      limits: {
        max_concurrency: null,
        requests_per_minute: null,
        tokens_per_minute: null,
        daily_token_limit: null,
        monthly_token_limit: null,
      },
    });
    await user.click(screen.getByRole('button', { name: '关闭并清除' }));

    await user.click(screen.getByRole('button', { name: '轮换 Team Agent' }));
    await user.clear(screen.getByLabelText('旧 Key 重叠秒数'));
    await user.type(screen.getByLabelText('旧 Key 重叠秒数'), '0');
    await user.click(screen.getByRole('button', { name: '轮换并显示新 Key' }));
    expect(await screen.findByText(rotatedRaw)).toBeTruthy();
    const rotateRequest = requests.find((request) => request.url.endsWith('/rotate'));
    expect(JSON.parse(String(rotateRequest?.init?.body))).toEqual({
      revision: 1,
      overlap_seconds: 0,
    });
    await user.click(screen.getByRole('button', { name: '关闭并清除' }));

    await user.click(screen.getByRole('button', { name: '撤销 Team Agent' }));
    expect(await screen.findByText('已撤销 Team Agent。')).toBeTruthy();
    expect(screen.queryByRole('heading', { name: 'Team Agent' })).toBeNull();
    expect(window.localStorage.length).toBe(0);
    expect(window.sessionStorage.length).toBe(0);
    expect(document.body.textContent).not.toContain(initialRaw);
    expect(document.body.textContent).not.toContain(rotatedRaw);
  });

  it('lists revoked keys and purges an unreferenced one after confirmation', async () => {
    const purgeRequests: string[] = [];
    vi.stubGlobal('fetch', async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = requestURL(input);
      if (url.endsWith('/api-keys')) return response({ items: [resource()] });
      if (url.endsWith('/logical-models')) return response({ items: [logicalModel()] });
      if (url.endsWith('/key-activity')) return response({ items: [] });
      if (url.endsWith('/inference-listeners')) return response({ openai: null, claude: null });
      if (url.endsWith('/api-keys/revoked')) {
        return response({
          items: [
            {
              id: 'revoked-1',
              name: 'Old Team Key',
              prefix: 'tm_live_OlDkEy…',
              revoked_at: 1_725_000_000_000,
              purgeable: true,
              blocked_by: '',
            },
            {
              id: 'revoked-2',
              name: 'Billed Key',
              prefix: 'tm_live_BiLlEd…',
              revoked_at: 1_725_000_000_000,
              purgeable: false,
              blocked_by: 'billing',
            },
          ],
        });
      }
      if (url.endsWith('/api-keys/revoked-1/purge') && init?.method === 'DELETE') {
        purgeRequests.push(url);
        expect((init.headers as Record<string, string>)['X-CSRF-Token']).toBe('csrf-token');
        return new Response(null, { status: 204, headers: { 'Cache-Control': 'no-store' } });
      }
      return response({ items: [] });
    });
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
    const user = userEvent.setup();
    render(<APIKeysPage />);

    expect(await screen.findByText('已撤销 Key')).toBeTruthy();
    // 有账单历史的已撤销 Key 保留显示并标注原因；可清除的展示按钮。
    expect(screen.getByText('Old Team Key')).toBeTruthy();
    expect(screen.getByText('有账单历史（保留）')).toBeTruthy();
    // 仅无引用的已撤销 Key 提供清除按钮。
    expect(screen.getAllByRole('button', { name: '清除数据' })).toHaveLength(1);

    // confirm 拒绝时不发请求。
    await user.click(screen.getByRole('button', { name: '清除数据' }));
    expect(purgeRequests).toHaveLength(0);

    confirm.mockReturnValue(true);
    await user.click(screen.getByRole('button', { name: '清除数据' }));
    await waitFor(() => expect(purgeRequests).toHaveLength(1));
    expect(await screen.findByText('已清除 Old Team Key 的数据。')).toBeTruthy();
  });
});
