import { cleanup, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import ModelsPage from './ModelsPage';

const now = 1_725_000_000_000;

function response(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json', 'Cache-Control': 'no-store' },
  });
}

function requestURL(input: RequestInfo | URL): string {
  return typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
}

function backend(overrides: Record<string, unknown> = {}) {
  return {
    id: 'backend-1',
    name: 'Local vLLM',
    base_url: 'http://private-inference.internal:8000',
    configured_provider: 'auto',
    effective_provider: 'vllm',
    provider_confidence: 'high',
    credential: { type: 'bearer', configured: true },
    enabled: true,
    revision: 1,
    health: {
      state: 'healthy',
      circuit: 'closed',
      consecutive_failures: 0,
      consecutive_successes: 1,
      last_probe_at: now,
      last_success_at: now,
      last_latency_ms: 18,
      last_reason_code: 'probe_ok',
      circuit_open_until: null,
    },
    model_summary: { available: 2, unavailable: 0 },
    created_at: now,
    updated_at: now,
    ...overrides,
  };
}

function physical(id = 'physical-1', upstreamModelID = 'Qwen2.5-7B-Instruct') {
  return {
    id,
    upstream_model_id: upstreamModelID,
    owned_by: 'vllm',
    availability: 'available',
    first_seen_at: now,
    last_seen_at: now,
    unavailable_since: null,
    metadata: {
      capabilities: {
        openai_models: { state: 'supported', source: 'models_endpoint', confidence: 'high' },
        chat_completions: {
          state: 'supported',
          source: 'provider_contract',
          confidence: 'medium',
        },
        streaming: {
          state: 'supported',
          source: 'provider_contract',
          confidence: 'medium',
        },
        tool_calling: { state: 'unknown', source: 'not_observed', confidence: 'low' },
        vision: { state: 'unknown', source: 'not_observed', confidence: 'low' },
      },
      context_window_tokens: {
        value: 32768,
        source: 'models_endpoint',
        confidence: 'high',
      },
    },
  };
}

function logical(overrides: Record<string, unknown> = {}) {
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
        created_at: now,
        updated_at: now,
      },
    ],
    created_at: now,
    updated_at: now,
    ...overrides,
  };
}

describe('logical model management page', () => {
  it('keeps logical models visible when a backend catalog fails', async () => {
    vi.stubGlobal('fetch', async (input: RequestInfo | URL) => {
      const url = requestURL(input);
      if (url.endsWith('/logical-models')) return response({ items: [logical()] });
      if (url.endsWith('/backends')) return response({ items: [backend()] });
      return response({ error: { code: 'unavailable', message: 'fixture unavailable' } }, 503);
    });
    render(<ModelsPage />);
    await waitFor(() => expect(screen.queryByText('正在组装模型目录…')).toBeNull());
    expect(await screen.findByRole('heading', { name: 'chat/default' })).toBeTruthy();
    expect((screen.getByRole('button', { name: '编辑' }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.queryByText('尚未创建逻辑模型')).toBeNull();
  });
  beforeEach(() => {
    window.localStorage.clear();
    window.sessionStorage.clear();
    document.cookie = 'tm_admin_csrf=csrf-token; Path=/; SameSite=Strict';
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
    document.cookie = 'tm_admin_csrf=; Max-Age=0; Path=/';
  });

  it('counts two serving instances and excludes retired models', async () => {
    const current = physical();
    const ids = ['backend-1', 'backend-2', 'backend-disabled'];
    vi.stubGlobal('fetch', async (input: RequestInfo | URL) => {
      const url = requestURL(input);
      if (url.endsWith('/logical-models')) return response({ items: [] });
      if (url.endsWith('/backends'))
        return response({
          items: ids.map((id) => backend({ id, name: id, enabled: id !== 'backend-disabled' })),
        });
      const id = ids.find((id) => url.includes('/' + id + '/models?'));
      if (!id) throw Error(url);
      return response({
        items: [
          {
            ...current,
            id: id + '-current',
            last_seen_at: Date.now() - 600000,
            detected_concurrency: 23,
            metadata: {
              ...current.metadata,
              reported_concurrency: {
                value: 23,
                source: 'vllm_kv_cache_max_concurrency',
                confidence: 'high',
              },
            },
          },
          {
            ...physical(id + '-old', 'previous-model'),
            availability: 'unavailable',
            unavailable_since: now,
          },
        ],
        next_cursor: null,
      });
    });
    render(<ModelsPage />);
    expect(await screen.findByText('1 种模型')).toBeTruthy();
    expect(screen.getByText('2', { selector: '.model-summary strong' })).toBeTruthy();
    const user = userEvent.setup();
    await user.click(screen.getByRole('button', { name: '创建逻辑模型' }));
    expect(screen.queryByText('previous-model')).toBeNull();
    expect(screen.getAllByPlaceholderText('23')).toHaveLength(2);
    expect(screen.getAllByText(/KV 估算 23/)).toHaveLength(2);
    await user.click(screen.getAllByRole('checkbox', { name: /KV 估算 23/ })[0]);
    const field = screen.getAllByPlaceholderText('23')[0] as HTMLInputElement;
    await user.type(field, '22');
    expect(field.value).toBe('22');
    expect(screen.getByText('手动并发')).toBeTruthy();
    expect(screen.getAllByText(/KV 估算 23/)).toHaveLength(2);
    await user.clear(field);
    expect(field.placeholder).toBe('23');
    expect(screen.queryByText('手动并发')).toBeNull();
    expect(screen.queryByRole('button', { name: '显示不可用实例' })).toBeNull();
  });

  it('loads paginated physical targets and renders only the safe routing projection', async () => {
    const requests: string[] = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = requestURL(input);
      requests.push(url);
      if (url === '/api/admin/v1/logical-models') return response({ items: [logical()] });
      if (url === '/api/admin/v1/backends') return response({ items: [backend()] });
      if (url === '/api/admin/v1/backends/backend-1/models?limit=200') {
        return response({ items: [physical()], next_cursor: 'next-page' });
      }
      if (url === '/api/admin/v1/backends/backend-1/models?limit=200&cursor=next-page') {
        return response({
          items: [physical('physical-2', 'Qwen2.5-14B-Instruct')],
          next_cursor: null,
        });
      }
      throw new Error(`unexpected request: ${url} ${init?.method ?? ''}`);
    });
    vi.stubGlobal('fetch', fetchMock);

    render(<ModelsPage />);

    expect(await screen.findByRole('heading', { name: 'chat/default' })).toBeTruthy();
    expect(screen.getByText('Qwen2.5-7B-Instruct')).toBeTruthy();
    await userEvent.setup().click(screen.getByRole('button', { name: '创建逻辑模型' }));
    expect(screen.getAllByText('Chat 已识别 · 流式已识别 · 32,768 context')).toHaveLength(2);
    expect(screen.getByText('2', { selector: '.model-summary strong' })).toBeTruthy();
    expect(document.body.textContent).not.toContain('private-inference.internal');
    expect(document.body.textContent).not.toContain('bearer');
    expect(requests).toContain(
      '/api/admin/v1/backends/backend-1/models?limit=200&cursor=next-page',
    );
    expect(window.localStorage.length).toBe(0);
    expect(window.sessionStorage.length).toBe(0);
  });

  it.each(['auto', 'manual', 'switch-to-auto'])(
    'creates a logical model with %s concurrency',
    async (mode) => {
      const requests: Array<{ url: string; init?: RequestInit }> = [];
      const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = requestURL(input);
        requests.push({ url, init });
        if (url === '/api/admin/v1/logical-models' && init?.method === 'GET') {
          return response({ items: [] });
        }
        if (url === '/api/admin/v1/backends') return response({ items: [backend()] });
        if (url === '/api/admin/v1/backends/backend-1/models?limit=200') {
          return response({ items: [physical()], next_cursor: null });
        }
        if (url === '/api/admin/v1/logical-models' && init?.method === 'POST') {
          return response(logical(), 201);
        }
        throw new Error(`unexpected request: ${url} ${init?.method ?? ''}`);
      });
      vi.stubGlobal('fetch', fetchMock);

      render(<ModelsPage />);
      const user = userEvent.setup();
      await screen.findByText('尚未创建逻辑模型');
      await user.click(screen.getByRole('button', { name: '创建逻辑模型' }));
      await user.type(screen.getByLabelText('对外模型 ID'), 'chat/default');
      await user.type(screen.getByLabelText('描述'), 'Default agent route');
      await user.click(screen.getByRole('checkbox', { name: /Qwen2.5-7B-Instruct/ }));
      expect(screen.getByLabelText('Qwen2.5-7B-Instruct 并发').getAttribute('placeholder')).toBe(
        '1',
      );
      if (mode !== 'auto') await user.type(screen.getByLabelText('Qwen2.5-7B-Instruct 并发'), '2');
      if (mode === 'switch-to-auto')
        await user.click(screen.getByRole('button', { name: '全部使用自动并发' }));
      const submitButton = screen
        .getAllByRole('button', { name: '创建逻辑模型' })
        .find((button) => button.getAttribute('type') === 'submit');
      expect(submitButton).toBeTruthy();
      await user.click(submitButton!);

      expect(await screen.findByRole('heading', { name: 'chat/default' })).toBeTruthy();
      const createRequest = requests.find(
        ({ url, init }) => url === '/api/admin/v1/logical-models' && init?.method === 'POST',
      );
      expect(new Headers(createRequest?.init?.headers).get('X-CSRF-Token')).toBe('csrf-token');
      expect(JSON.parse(String(createRequest?.init?.body))).toEqual({
        name: 'chat/default',
        description: 'Default agent route',
        enabled: true,
        targets: [
          {
            physical_model_id: 'physical-1',
            enabled: true,
            weight: 100,
            max_concurrency: mode === 'manual' ? 2 : 0,
            ...(mode !== 'manual' ? { auto_concurrency: true } : {}),
          },
        ],
      });
    },
  );

  it('opens and saves legacy tag-only rules without adding explicit targets', async () => {
    const rules = [
      { target_tags: ['long'], target_ids: null },
      { required_capabilities: ['vision'] },
    ];
    const model = logical({ rules: [{ ...rules[0], protocol: 'openai' }, rules[1]] });
    let saved: unknown;
    vi.stubGlobal('fetch', async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = requestURL(input);
      if (url.endsWith('/logical-models')) return response({ items: [model] });
      if (url.endsWith('/backends')) return response({ items: [backend()] });
      if (url.endsWith('/models?limit=200'))
        return response({ items: [physical()], next_cursor: null });
      if (url.endsWith('/logical-models/logical-1') && init?.method === 'PATCH') {
        saved = JSON.parse(String(init.body)).rules;
        return response(model);
      }
      return response({ items: [] });
    });
    const user = userEvent.setup();
    render(<ModelsPage />);
    await user.click(await screen.findByRole('button', { name: '编辑' }));
    await user.click(screen.getByText('路由规则 · 2'));
    expect(await screen.findByDisplayValue('long')).toBeTruthy();
    await user.type(screen.getByLabelText('描述'), ' updated');
    await user.click(screen.getByRole('button', { name: '保存模型池' }));
    await waitFor(() =>
      expect(saved).toEqual([
        { protocol: 'openai', target_tags: ['long'], target_ids: [] },
        { required_capabilities: ['vision'], target_ids: [] },
      ]),
    );
  });

  it('reloads after a revision conflict and archives only after explicit confirmation', async () => {
    let listCalls = 0;
    const requests: Array<{ url: string; init?: RequestInit }> = [];
    vi.spyOn(window, 'confirm').mockReturnValue(true);
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = requestURL(input);
      requests.push({ url, init });
      if (url === '/api/admin/v1/logical-models' && init?.method === 'GET') {
        listCalls += 1;
        return response({ items: [logical({ revision: listCalls })] });
      }
      if (url === '/api/admin/v1/backends') return response({ items: [backend()] });
      if (url === '/api/admin/v1/backends/backend-1/models?limit=200') {
        return response({ items: [physical()], next_cursor: null });
      }
      if (url === '/api/admin/v1/logical-models/logical-1' && init?.method === 'PATCH') {
        return response(
          { error: { code: 'revision_conflict', message: '模型池已被其他管理员修改。' } },
          409,
        );
      }
      if (url === '/api/admin/v1/logical-models/logical-1' && init?.method === 'DELETE') {
        return new Response(null, { status: 204 });
      }
      throw new Error(`unexpected request: ${url} ${init?.method ?? ''}`);
    });
    vi.stubGlobal('fetch', fetchMock);

    render(<ModelsPage />);
    const user = userEvent.setup();
    expect(await screen.findByRole('heading', { name: 'chat/default' })).toBeTruthy();
    await user.click(screen.getByRole('button', { name: '编辑' }));
    await user.clear(screen.getByLabelText('描述'));
    await user.type(screen.getByLabelText('描述'), 'Concurrent change');
    await user.click(screen.getByRole('button', { name: '保存模型池' }));

    expect(await screen.findByRole('alert')).toHaveProperty(
      'textContent',
      expect.stringContaining('模型池已被其他管理员修改。'),
    );
    await waitFor(() => expect(listCalls).toBe(2));

    await user.click(screen.getByRole('button', { name: '归档 chat/default' }));
    expect(window.confirm).toHaveBeenCalledWith(
      '确定归档“chat/default”？它将不再对推理调用方可见。',
    );
    await waitFor(() => expect(screen.queryByRole('heading', { name: 'chat/default' })).toBeNull());
    const archiveRequest = requests.find(({ init }) => init?.method === 'DELETE');
    expect(new Headers(archiveRequest?.init?.headers).get('X-CSRF-Token')).toBe('csrf-token');
    expect(JSON.parse(String(archiveRequest?.init?.body))).toEqual({ revision: 2 });
  });
});
