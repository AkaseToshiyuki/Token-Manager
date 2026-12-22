import { act, cleanup, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import UsagePage from './UsagePage';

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

function metrics(overrides: Record<string, unknown> = {}) {
  return {
    requests: 4,
    succeeded: 3,
    failed: 1,
    canceled: 0,
    metered_requests: 3,
    input_tokens: 12,
    output_tokens: 5,
    total_tokens: 17,
    exact_tokens: 17,
    estimated_tokens: 0,
    average_queue_us: 2500,
    average_ttft_us: 120000,
    average_output_tps_milli: 24500,
    ...overrides,
  };
}

function report(url?: string) {
  const query = new URL(url ?? '/', 'http://localhost').searchParams;
  const bucket = query.get('bucket') ?? 'hour';
  return {
    generated_at: now,
    from: Number(query.get('from') ?? now - 24 * 60 * 60_000),
    to: Number(query.get('to') ?? now),
    bucket,
    bucket_ms: bucket === 'minute' ? 60_000 : bucket === 'day' ? 86_400_000 : 3_600_000,
    filters: Object.fromEntries([...query].filter(([key]) => key.endsWith('_id'))),
    summary: metrics(),
    series: [
      {
        start_at: now - 2 * 60 * 60_000,
        ...metrics({
          requests: 1,
          succeeded: 1,
          failed: 0,
          metered_requests: 1,
          input_tokens: 5,
          cached_input_tokens: 3,
          output_tokens: 2,
          total_tokens: 7,
          exact_tokens: 7,
        }),
      },
      {
        start_at: now - 60 * 60_000,
        ...metrics({
          requests: 3,
          succeeded: 2,
          failed: 1,
          metered_requests: 2,
          input_tokens: 7,
          output_tokens: 3,
          total_tokens: 10,
          exact_tokens: 10,
        }),
      },
    ],
    by_api_key: [{ id: 'key-1', name: 'Agent Team', ...metrics() }],
    by_logical_model: [{ id: 'logical-1', name: 'chat/default', ...metrics() }],
    by_backend: [{ id: 'backend-1', name: 'Local vLLM', ...metrics() }],
  };
}

function usageFixture(usage: (url: string) => Promise<Response> | Response, catalogFails = false) {
  const mock = vi.fn(async (input: RequestInfo | URL) => {
    const url = requestURL(input);
    if (url.includes('/usage?')) return usage(url);
    return catalogFails && url.endsWith('/backends') ? response({}, 503) : response({ items: [] });
  });
  vi.stubGlobal('fetch', mock);
  return mock;
}

describe('usage analytics page', () => {
  beforeEach(() => {
    vi.spyOn(Date, 'now').mockReturnValue(now);
    window.localStorage.clear();
    window.sessionStorage.clear();
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('renders metering quality and filters without exposing backend secrets', async () => {
    const requests: Array<{ url: string; init?: RequestInit }> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = requestURL(input);
      requests.push({ url, init });
      if (url === '/api/admin/v1/api-keys') {
        return response({
          items: [
            {
              id: 'key-1',
              name: 'Agent Team',
              prefix: 'tm_live_AbCd12…',
              priority: 2,
              status: 'active',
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
              revision: 1,
              created_at: now,
              updated_at: now,
            },
          ],
        });
      }
      if (url === '/api/admin/v1/logical-models') {
        return response({
          items: [
            {
              id: 'logical-1',
              name: 'chat/default',
              description: '',
              enabled: true,
              revision: 1,
              targets: [],
              created_at: now,
              updated_at: now,
            },
          ],
        });
      }
      if (url === '/api/admin/v1/backends') {
        return response({
          items: [
            {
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
                last_latency_ms: 12,
                last_reason_code: 'probe_ok',
                circuit_open_until: null,
              },
              model_summary: { available: 1, unavailable: 0 },
              created_at: now,
              updated_at: now,
            },
          ],
        });
      }
      if (url.startsWith('/api/admin/v1/usage?')) return response(report(url));
      throw new Error(`unexpected request: ${url}`);
    });
    vi.stubGlobal('fetch', fetchMock);

    render(<UsagePage />);

    expect(await screen.findByText('API Key 用量')).toBeTruthy();
    // 实时路由压力 section 已随功能下架（0.2.10）。
    expect(screen.queryByRole('heading', { name: '实时路由压力' })).toBeNull();
    expect(screen.getByText('17', { selector: '.metric-card__copy strong' })).toBeTruthy();
    expect(screen.getByText('24.5 tok/s', { selector: '.metric-card__copy strong' })).toBeTruthy();
    expect(screen.getByText('Agent Team', { selector: '.usage-table strong' })).toBeTruthy();
    expect(screen.getByText('chat/default', { selector: '.usage-table strong' })).toBeTruthy();
    expect(screen.queryByText('后端推理压力')).toBeNull();
    const bar = document.querySelector('.usage-chart__bar')!;
    expect(bar.querySelectorAll('i')).toHaveLength(3);
    const user = userEvent.setup();
    await user.hover(bar);
    expect(screen.getByRole('tooltip').textContent).toContain('输入命中 3');
    expect(screen.getByRole('tooltip').textContent).toContain('输入未命中 2');
    await user.click(screen.getByRole('button', { name: '输入命中' }));
    expect(bar.querySelectorAll('i')).toHaveLength(2);
    expect(document.body.textContent).not.toContain('private-inference.internal');
    expect(document.body.textContent).not.toContain('bearer');
    expect(window.localStorage.length).toBe(0);
    expect(window.sessionStorage.length).toBe(0);

    const initialUsage = requests.find(({ url }) => url.startsWith('/api/admin/v1/usage?'));
    expect(initialUsage?.url).toBe(
      `/api/admin/v1/usage?from=${now - 24 * 60 * 60_000}&to=${now}&bucket=hour`,
    );
    expect(initialUsage?.init?.cache).toBe('no-store');
    expect(initialUsage?.init?.credentials).toBe('same-origin');

    await user.selectOptions(screen.getByLabelText('后端筛选'), 'backend-1');
    await waitFor(() =>
      expect(requests.some(({ url }) => url.endsWith('&bucket=hour&backend_id=backend-1'))).toBe(
        true,
      ),
    );
  });

  it('hides superseded data, rejects a mismatched echoed query and retries; delayed responses cannot re-enable old exports', async () => {
    let release!: () => void;
    let wrong = true;
    const mock = usageFixture((url) => {
      if (url.includes('backend_id=') && url.includes('bucket=hour'))
        return new Promise((resolve) => {
          release = () => resolve(response(report(url)));
        });
      const item = report(url);
      if (url.includes('bucket=minute') && wrong) item.filters = {};
      return response(item);
    }, true);
    render(<UsagePage />);
    const user = userEvent.setup();
    const download = screen.getByRole<HTMLButtonElement>('button', { name: '导出用量 CSV' });
    await waitFor(() => expect(download.disabled).toBe(false));
    expect(screen.queryByText(/实时路由压力/)).toBeNull();
    expect(screen.getByText(/后端筛选目录加载失败/)).toBeTruthy();
    const initial = screen.getByRole('button', { name: '24 小时', pressed: true });
    expect(initial).toBeTruthy();
    await user.selectOptions(screen.getByLabelText('后端筛选'), 'backend-1');
    expect(screen.getByText(/正在聚合/)).toBeTruthy();
    expect(screen.queryByLabelText('用量关键指标')).toBeNull();
    expect(download.disabled).toBe(true);
    const hour = screen.getByRole('button', { name: '1 小时' });
    hour.focus();
    await user.keyboard('{Enter}');
    await screen.findByText(/用量查询失败/);
    expect(screen.getByRole('button', { name: '1 小时', pressed: true })).toBeTruthy();
    await act(async () => release());
    expect(download.disabled).toBe(true);
    expect(screen.queryByLabelText('用量关键指标')).toBeNull();
    wrong = false;
    await user.click(screen.getByRole('button', { name: '刷新' }));
    await waitFor(() => expect(download.disabled).toBe(false));
    // pressure 轮询已下架：不应对 /runtime/pressure 发起任何请求。
    expect(
      mock.mock.calls.filter(([input]) => requestURL(input).includes('/runtime/pressure')),
    ).toHaveLength(0);
    await user.click(screen.getByText('查看时间桶数据'));
    const buckets = screen.getByRole('table', { name: '各时间桶精确用量' });
    expect(within(buckets).getAllByRole('row')).toHaveLength(3);
  });

  it('separates a successful empty report from failed requests and zero-token usage', async () => {
    let empty = true;
    usageFixture((url) => {
      const item = report(url);
      const zero = metrics({
        requests: empty ? 0 : 1,
        succeeded: 0,
        failed: 0,
        canceled: 0,
        metered_requests: 0,
        input_tokens: 0,
        output_tokens: 0,
        total_tokens: 0,
        exact_tokens: 0,
      });
      return response({
        ...item,
        summary: zero,
        series: [{ ...zero, start_at: now }],
        by_backend: [],
        by_logical_model: [],
        by_api_key: [],
      });
    });
    render(<UsagePage />);
    const button = screen.getByRole<HTMLButtonElement>('button', { name: '导出用量 CSV' });
    expect(await screen.findByText(/没有匹配的用量记录/)).toBeTruthy();
    expect(button.disabled).toBe(true);
    empty = false;
    await userEvent.setup().click(screen.getByRole('button', { name: '刷新' }));
    await waitFor(() => expect(button.disabled).toBe(false));
    expect(screen.queryByText(/没有匹配的用量记录/)).toBeNull();
  });
});

it('unfinished requests leave the terminal success rate intact', async () => {
  try {
    usageFixture((url) =>
      response({
        ...report(url),
        summary: metrics({
          requests: 2,
          succeeded: 1,
          failed: 0,
          canceled: 0,
          metered_requests: 1,
        }),
      }),
    );
    render(<UsagePage />);
    const grid = await screen.findByRole('region', { name: '用量关键指标' });
    const card = within(grid).getByText('已结束请求成功率').closest('article')!;
    expect(card.querySelector('strong')?.textContent).toBe('100%');
  } finally {
    cleanup();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  }
});
