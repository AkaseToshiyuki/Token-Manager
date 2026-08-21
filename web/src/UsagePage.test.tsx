import { cleanup, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import UsagePage from './UsagePage';

const now = 1_725_000_000_000;

function response(body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status: 200,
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

function report() {
  return {
    generated_at: now,
    from: now - 24 * 60 * 60_000,
    to: now,
    bucket: 'hour',
    bucket_ms: 60 * 60_000,
    filters: {},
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
      if (url === '/api/admin/v1/runtime/pressure') {
        return response({
          generated_at: now,
          queue: {
            waiting: 2,
            estimated_work_milli: 120500,
            by_priority: [0, 0, 2, 0, 0, 0, 0, 0, 0, 0, 0],
          },
          targets: [
            {
              logical_model_id: 'logical-1',
              logical_model_revision: 1,
              physical_model_id: 'physical-1',
              backend_id: 'backend-1',
              backend_revision: 1,
              weight: 100,
              max_concurrency: 4,
              inflight: 3,
              inflight_work_milli: 80000,
              samples: 9,
              ewma_ttft_us: 80000,
              ewma_output_tps_milli: 31250,
              error_penalty_us: 0,
            },
          ],
        });
      }
      if (url.startsWith('/api/admin/v1/usage?')) return response(report());
      throw new Error(`unexpected request: ${url}`);
    });
    vi.stubGlobal('fetch', fetchMock);

    render(<UsagePage />);

    expect(await screen.findByText('API Key 用量')).toBeTruthy();
    expect(screen.getByRole('heading', { name: '实时路由压力' })).toBeTruthy();
    expect(screen.getByText('3 / 4')).toBeTruthy();
    expect(screen.getByText('P2 · 2')).toBeTruthy();
    expect(screen.getByText('31.3 tok/s')).toBeTruthy();
    expect(screen.getByText('17', { selector: '.metric-card__copy strong' })).toBeTruthy();
    expect(screen.getByText('24.5 tok/s', { selector: '.metric-card__copy strong' })).toBeTruthy();
    expect(screen.getByText('Agent Team', { selector: '.usage-table strong' })).toBeTruthy();
    expect(screen.getByText('chat/default', { selector: '.usage-table strong' })).toBeTruthy();
    expect(screen.getAllByText('Local vLLM', { selector: '.usage-table strong' })).toHaveLength(2);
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

    const user = userEvent.setup();
    await user.selectOptions(screen.getByLabelText('后端筛选'), 'backend-1');
    await waitFor(() =>
      expect(requests.some(({ url }) => url.endsWith('&bucket=hour&backend_id=backend-1'))).toBe(
        true,
      ),
    );
  });
});
