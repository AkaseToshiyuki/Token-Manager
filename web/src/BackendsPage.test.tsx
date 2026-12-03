import { cleanup, render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import BackendsPage from './BackendsPage';

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function backend(overrides: Record<string, unknown> = {}) {
  return {
    id: 'backend-1',
    name: 'Local vLLM',
    base_url: 'http://localhost:8000',
    configured_provider: 'auto',
    effective_provider: 'vllm',
    provider_confidence: 'high',
    credential: { type: 'none', configured: false },
    enabled: true,
    revision: 1,
    health: {
      state: 'healthy',
      circuit: 'closed',
      consecutive_failures: 0,
      consecutive_successes: 1,
      last_probe_at: 1_725_000_000_000,
      last_success_at: 1_725_000_000_000,
      last_latency_ms: 18,
      last_reason_code: 'probe_ok',
      circuit_open_until: null,
    },
    model_summary: { available: 2, unavailable: 0 },
    created_at: 1_725_000_000_000,
    updated_at: 1_725_000_000_000,
    ...overrides,
  };
}

function requestURL(input: RequestInfo | URL): string {
  return typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
}

describe('backend management page', () => {
  beforeEach(() => {
    window.localStorage.clear();
    document.cookie = 'tm_admin_csrf=csrf-token; Path=/; SameSite=Strict';
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
    document.cookie = 'tm_admin_csrf=; Max-Age=0; Path=/';
  });

  it('does not show an empty pool after the backend directory fails', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => jsonResponse({}, 503)),
    );
    render(<BackendsPage />);
    await screen.findByRole('alert');
    expect(screen.queryByText('尚未登记推理后端')).toBeNull();
    expect(screen.getByLabelText('后端概况').textContent).not.toContain('0');
  });

  it('loads safe backend resources and probes with revision and CSRF protection', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = requestURL(input);
      if (url === '/api/admin/v1/backends' && init?.method === 'GET') {
        return jsonResponse({ items: [backend()] });
      }
      if (url === '/api/admin/v1/backends/backend-1/probe') {
        if (!init) throw new Error('missing probe request options');
        expect(init?.method).toBe('POST');
        expect(new Headers(init.headers).get('X-CSRF-Token')).toBe('csrf-token');
        expect(JSON.parse(String(init.body))).toEqual({ revision: 1 });
        return jsonResponse(backend({ revision: 2 }));
      }
      throw new Error(`unexpected request: ${url}`);
    });
    vi.stubGlobal('fetch', fetchMock);

    render(<BackendsPage />);
    const user = userEvent.setup();

    expect(await screen.findByRole('heading', { name: 'Local vLLM' })).toBeTruthy();
    expect(screen.getByText('2', { selector: 'dd' })).toBeTruthy();
    expect(document.body.textContent).not.toContain('secret');

    await user.click(screen.getByRole('button', { name: '立即探测' }));
    expect(await screen.findByRole('status')).toHaveProperty(
      'textContent',
      '“Local vLLM”探测完成。',
    );
  });

  it('tests and creates a backend without persisting or retaining its bearer token', async () => {
    const createResult = backend({
      id: 'backend-2',
      name: 'Private llama.cpp',
      base_url: 'http://10.0.0.12:8080',
      configured_provider: 'llama_cpp',
      effective_provider: '',
      provider_confidence: '',
      credential: { type: 'bearer', configured: true },
      enabled: false,
      health: {
        state: 'disabled',
        circuit: 'closed',
        consecutive_failures: 0,
        consecutive_successes: 0,
        last_probe_at: null,
        last_success_at: null,
        last_latency_ms: null,
        last_reason_code: 'catalog_backend_disabled',
        circuit_open_until: null,
      },
      model_summary: { available: 0, unavailable: 0 },
    });
    const requests: Array<{ url: string; init?: RequestInit }> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = requestURL(input);
      requests.push({ url, init });
      if (url === '/api/admin/v1/backends' && init?.method === 'GET') {
        return jsonResponse({ items: [] });
      }
      if (url === '/api/admin/v1/backends/test') {
        return jsonResponse({
          effective_provider: 'llama_cpp',
          provider_confidence: 'high',
          health_state: 'healthy',
          reason_code: 'probe_ok',
          latency_ms: 12,
          model_count: 1,
          evidence: [],
        });
      }
      if (url === '/api/admin/v1/backends' && init?.method === 'POST') {
        return jsonResponse(createResult, 201);
      }
      throw new Error(`unexpected request: ${url}`);
    });
    vi.stubGlobal('fetch', fetchMock);

    render(<BackendsPage />);
    const user = userEvent.setup();
    await screen.findByText('尚未登记推理后端');
    await user.click(screen.getByRole('button', { name: '添加后端' }));
    const generic = screen.getByRole<HTMLOptionElement>('option', { name: /Ollama、LM Studio/ });
    expect(generic.value).toBe('generic_openai');
    await user.clear(screen.getByLabelText('名称'));
    await user.type(screen.getByLabelText('名称'), 'Private llama.cpp');
    await user.clear(screen.getByLabelText('API 地址'));
    await user.type(screen.getByLabelText('API 地址'), 'http://10.0.0.12:8080');
    await user.selectOptions(screen.getByLabelText('服务类型'), 'llama_cpp');
    await user.selectOptions(screen.getByLabelText('上游鉴权'), 'bearer');
    await user.type(screen.getByLabelText('Bearer Token'), 'temporary-secret');

    await user.click(screen.getByRole('button', { name: '测试连接' }));
    expect(await screen.findByText('连接测试通过')).toBeTruthy();
    expect((screen.getByLabelText('Bearer Token') as HTMLInputElement).value).toBe('');

    await user.type(screen.getByLabelText('Bearer Token'), 'replacement-secret');
    await user.click(screen.getByRole('checkbox', { name: /创建后启用/ }));
    await user.click(screen.getByRole('button', { name: '登记后端' }));
    expect(await screen.findByRole('heading', { name: 'Private llama.cpp' })).toBeTruthy();

    const mutations = requests.filter((request) => request.init?.method === 'POST');
    expect(mutations).toHaveLength(2);
    for (const request of mutations) {
      expect(new Headers(request.init?.headers).get('X-CSRF-Token')).toBe('csrf-token');
    }
    expect(JSON.parse(String(mutations[1].init?.body))).toEqual({
      name: 'Private llama.cpp',
      base_url: 'http://10.0.0.12:8080',
      provider: 'llama_cpp',
      enabled: false,
      credential: { type: 'bearer', secret: 'replacement-secret' },
    });
    expect(document.body.textContent).not.toContain('replacement-secret');
    expect(window.localStorage.length).toBe(0);
  });

  it('reloads the catalog instead of overwriting a concurrent edit', async () => {
    let listCalls = 0;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = requestURL(input);
      if (url === '/api/admin/v1/backends' && init?.method === 'GET') {
        listCalls += 1;
        return jsonResponse({
          items: [backend(listCalls === 1 ? {} : { name: 'Renamed elsewhere', revision: 2 })],
        });
      }
      if (url === '/api/admin/v1/backends/backend-1' && init?.method === 'PATCH') {
        expect(JSON.parse(String(init.body)).revision).toBe(1);
        return jsonResponse(
          { error: { code: 'revision_conflict', message: 'Backend 已被其他操作修改' } },
          409,
        );
      }
      throw new Error(`unexpected request: ${url}`);
    });
    vi.stubGlobal('fetch', fetchMock);

    render(<BackendsPage />);
    const user = userEvent.setup();
    await screen.findByRole('heading', { name: 'Local vLLM' });
    await user.click(screen.getByRole('button', { name: '编辑' }));
    await user.clear(screen.getByLabelText('名称'));
    await user.type(screen.getByLabelText('名称'), 'My stale edit');
    await user.click(screen.getByRole('button', { name: '保存更改' }));

    expect(await screen.findByRole('heading', { name: 'Renamed elsewhere' })).toBeTruthy();
    expect(screen.queryByRole('heading', { name: '编辑 Local vLLM' })).toBeNull();
    expect(screen.getByRole('alert').textContent).toContain('目录已刷新，请重新编辑');
    expect(listCalls).toBe(2);
  });
});
