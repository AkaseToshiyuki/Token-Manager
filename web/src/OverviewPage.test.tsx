import { cleanup, render, screen, within, act } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';
import OverviewPage from './OverviewPage';
import type { AuthSession } from './adminApi';

const session: AuthSession = {
  authenticated: true,
  user: { id: 'owner', username: 'owner', display_name: '管理员', role: 'owner' },
};
const overview = {
  generated_at: 1791388800000,
  from: 1791302400000,
  to: 1791388800000,
  backends: 3,
  healthy_backends: 2,
  logical_models: 4,
  active_keys: 6,
  unresolved_incidents: 1,
  usage: {
    requests: 10,
    succeeded: 6,
    failed: 1,
    canceled: 1,
    metered_requests: 7,
    input_tokens: 1200,
    output_tokens: 300,
    total_tokens: 1500,
    exact_tokens: 1500,
    estimated_tokens: 0,
    average_queue_us: 1000,
    average_ttft_us: 125000,
    average_output_tps_milli: 25000,
  },
};
const pressure = {
  generated_at: overview.generated_at,
  queue: { waiting: 3, estimated_work_milli: 10, by_priority: Array(11).fill(0) },
  targets: [],
};
const response = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.useRealTimers();
});

describe('live overview', () => {
  it('shows real counts, rolling usage and finished-request success rate', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string, init: RequestInit) => {
        expect(init.credentials).toBe('same-origin');
        expect(init.cache).toBe('no-store');
        return response(url.endsWith('/overview') ? overview : pressure);
      }),
    );
    render(<OverviewPage session={session} />);
    expect(await screen.findByText('1 个待处理告警')).toBeTruthy();
    expect(screen.getByText('75.0%')).toBeTruthy();
    expect(screen.getByText('70.0%')).toBeTruthy();
    expect(screen.getByText('125 ms')).toBeTruthy();
    expect(
      within(screen.getByRole('region', { name: '关键指标' })).getByText('1,500'),
    ).toBeTruthy();
    expect(screen.queryByText('调度器未启用')).toBeNull();
  });

  it('retains old values and labels a failed refresh as stale', async () => {
    let fail = false;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string) =>
        fail
          ? response({ error: { code: 'unavailable', message: '暂时不可用' } }, 503)
          : response(url.endsWith('/overview') ? overview : pressure),
      ),
    );
    render(<OverviewPage session={session} />);
    await screen.findByText('1 个待处理告警');
    fail = true;
    await userEvent.setup().click(screen.getByRole('button', { name: '刷新总览' }));
    expect((await screen.findByRole('alert')).textContent).toContain('可能已过期');
    expect(screen.getByText('75.0%')).toBeTruthy();
  });

  it('shows unknown counts on initial failure and rejects inconsistent totals', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string) =>
        url.endsWith('/overview')
          ? response({ ...overview, usage: { ...overview.usage, total_tokens: 0 } })
          : response({ error: { code: 'unavailable' } }, 503),
      ),
    );
    render(<OverviewPage session={session} />);
    await screen.findByRole('alert');
    expect(within(screen.getByRole('region', { name: '关键指标' })).getAllByText('—')).toHaveLength(
      4,
    );
    expect(screen.queryByText('当前没有未解决告警')).toBeNull();
  });

  it('keeps missing timing and no-request percentages unknown', async () => {
    const empty = {
      ...overview,
      usage: {
        requests: 0,
        succeeded: 0,
        failed: 0,
        canceled: 0,
        metered_requests: 0,
        input_tokens: 0,
        output_tokens: 0,
        total_tokens: 0,
        exact_tokens: 0,
        estimated_tokens: 0,
        average_queue_us: null,
        average_ttft_us: null,
        average_output_tps_milli: null,
      },
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string) => response(url.endsWith('/overview') ? empty : pressure)),
    );
    render(<OverviewPage session={session} />);
    expect(await screen.findByText(/还没有推理请求/)).toBeTruthy();
    expect(screen.queryByText('0.0%')).toBeNull();
  });

  it('pauses hidden-tab polling and aborts pending requests on unmount', async () => {
    vi.useFakeTimers();
    let hidden = true;
    vi.spyOn(document, 'hidden', 'get').mockImplementation(() => hidden);
    const signals: AbortSignal[] = [];
    const fetchMock = vi.fn((_url: string, init: RequestInit) => {
      signals.push(init.signal as AbortSignal);
      return new Promise<Response>(() => {});
    });
    vi.stubGlobal('fetch', fetchMock);
    const view = render(<OverviewPage session={session} />);
    await act(async () => {
      vi.advanceTimersByTime(60000);
    });
    expect(fetchMock).not.toHaveBeenCalled();
    hidden = false;
    await act(async () => {
      document.dispatchEvent(new Event('visibilitychange'));
    });
    expect(fetchMock).toHaveBeenCalledTimes(2);
    view.unmount();
    expect(signals.every((signal) => signal.aborted)).toBe(true);
  });
});
