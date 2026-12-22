import { cleanup, render, screen, within, act } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';
import OverviewPage from './OverviewPage';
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
  waiting: 3,
  inflight: 1,
  times: [overview.generated_at - 1000, overview.generated_at],
  waiting_history: [2, 3],
  failovers: [{ route_id: 'r', from: 'a', to: 'b', state: 'succeeded', at: overview.generated_at }],
  inflight_history: [0, 1],
  resources: [
    {
      kind: 'route',
      id: 'r',
      input_tokens: 31,
      output_tokens: 12,
      history: {
        input_tokens: [0, 31],
        output_tokens: [0, 12],
        inflight: [0, 1],
        rpm: [0, 3],
        ttft_ms: [null, 30],
        output_tps: [null, 12.5],
      },
      name: '本地路由',
      state: 'healthy',
      rpm: 3,
      inflight: 1,
      ttft_ms: 30,
      output_tps: 12.5,
    },
    {
      kind: 'backend',
      id: 'b',
      slots: 12,
      sessions: 9,
      cache_hit_pct: 81.25,
      input_tokens: 0,
      output_tokens: 0,
      history: {
        input_tokens: [0, 0],
        output_tokens: [0, 0],
        inflight: [0, 0],
        rpm: [0, 0],
        ttft_ms: [null, null],
        output_tps: [null, null],
      },
      name: '空闲后端',
      state: 'disabled',
      rpm: 0,
      inflight: 0,
      ttft_ms: null,
      output_tps: null,
    },
  ],
};
const runtime = {
  generated_at: overview.generated_at,
  routes: [
    {
      logical_model_id: 'r',
      route_name: '本地路由',
      slots_total: 2,
      slots_used: 1,
      requests: [
        {
          request_id: 'r1',
          api_key_id: 'key-1',
          api_key_name: 'Dashboard Key',
          backend_id: 'b',
          started_at: overview.generated_at - 2000,
          elapsed_ms: 2000,
          priority: 3,
          input_tokens: 100,
          input_observed: false,
          output_tokens: 25,
          first_token_ms: 180,
          output_tps_milli: 12500,
        },
      ],
    },
  ],
  queue: { items: [] },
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
        return response(
          url.endsWith('/overview')
            ? overview
            : url.endsWith('/runtime/inflight')
              ? runtime
              : pressure,
        );
      }),
    );
    render(<OverviewPage />);
    expect(await screen.findByText('1 个待处理告警')).toBeTruthy();
    expect(screen.getAllByText('本地路由').length).toBeGreaterThanOrEqual(1);
    expect(screen.getByText('空闲后端')).toBeTruthy();
    expect(screen.getByText('a → 空闲后端')).toBeTruthy();
    expect(screen.getByText('已切换')).toBeTruthy();
    expect(screen.getByText('81.3%')).toBeTruthy();
    expect(screen.getByText('0 / 12')).toBeTruthy();
    expect(screen.getByText('绑定会话').parentElement?.textContent).toContain('9');
    expect(screen.getAllByRole('img', { name: '输入 Token/分最近一分钟趋势' })).toHaveLength(2);
    expect(within(screen.getByRole('region', { name: '性能监测' })).getByText('31')).toBeTruthy();
    expect(screen.getAllByText('12.5 tok/s').length).toBeGreaterThanOrEqual(1);
    expect(screen.getByText('75.0%')).toBeTruthy();
    expect(screen.getByText('70.0%')).toBeTruthy();
    expect(screen.getByText('125 ms')).toBeTruthy();
    expect(
      within(screen.getByRole('region', { name: '关键指标' })).getByText('1,500'),
    ).toBeTruthy();
    expect(screen.queryByText('调度器未启用')).toBeNull();
    expect(screen.queryByText(/欢迎回来|INFERENCE WORKSPACE|GET CONNECTED/)).toBeNull();
    expect(screen.getByText('用量计量覆盖率')).toBeTruthy();
    expect(screen.getByRole('link', { name: '用量分析' }).getAttribute('href')).toBe('#/usage');
  });

  it('keeps the last valid total speed on malformed values or misaligned series', async () => {
    let speed: unknown = 42.5;
    let history: unknown = [null, 42.5];
    const source = pressure.resources[0];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string) => {
        if (url.endsWith('/overview')) return response(overview);
        if (url.endsWith('/runtime/inflight')) return response(runtime);
        return response({
          ...pressure,
          resources: [
            {
              ...source,
              output_tps_total: speed,
              history: { ...source.history, output_tps_total: history },
            },
          ],
        });
      }),
    );
    const user = userEvent.setup();
    render(<OverviewPage />);
    await screen.findByText('42.5 tok/s');
    for (const [value, series] of [
      ['bad', [null, 42]],
      [3, [3]],
      [3, [null, -1]],
    ]) {
      speed = value;
      history = series;
      await user.click(screen.getByRole('button', { name: '刷新总览' }));
      expect((await screen.findByRole('alert')).textContent).toContain('显示上次数据');
      expect(screen.getByText('42.5 tok/s')).toBeTruthy();
    }
  });

  it('does not undo a queue reorder when an earlier refresh finishes late', async () => {
    const queued = (name: string, first: boolean) => ({
      request_id: name,
      api_key_id: name,
      api_key_name: name,
      logical_model_id: 'r',
      route_name: 'route',
      priority: 3,
      waited_ms: 5000,
      can_move_up: !first,
      can_move_down: first,
    });
    const initial = {
      ...runtime,
      queue: { items: [queued('Alpha', true), queued('Beta', false)] },
    };
    let finish!: (response: Response) => void;
    const pending = new Promise<Response>((resolve) => {
      finish = resolve;
    });
    let delay = false;
    vi.spyOn(document, 'cookie', 'get').mockReturnValue('tm_admin_csrf=fixture');
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string) => {
        if (url.endsWith('/runtime/queue/reorder'))
          return response({
            ...runtime,
            queue: { items: [queued('Beta', true), queued('Alpha', false)] },
          });
        if (url.endsWith('/runtime/inflight')) return delay ? pending : response(initial);
        return response(url.endsWith('/overview') ? overview : pressure);
      }),
    );
    const user = userEvent.setup();
    render(<OverviewPage />);
    await screen.findByLabelText('上移 Beta');
    delay = true;
    await user.click(screen.getByRole('button', { name: '刷新总览' }));
    await user.click(screen.getByLabelText('上移 Beta'));
    const first = () => (screen.getByLabelText('上移 Beta') as HTMLButtonElement).disabled;
    expect(first()).toBe(true);
    await act(async () => finish(response(initial)));
    expect(first()).toBe(true);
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
    render(<OverviewPage />);
    await screen.findByText('1 个待处理告警');
    fail = true;
    await userEvent.setup().click(screen.getByRole('button', { name: '刷新总览' }));
    expect((await screen.findByRole('alert')).textContent).toContain('显示上次数据');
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
    render(<OverviewPage />);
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
      vi.fn(async (url: string) =>
        response(
          url.endsWith('/overview')
            ? empty
            : url.endsWith('/runtime/inflight')
              ? runtime
              : pressure,
        ),
      ),
    );
    render(<OverviewPage />);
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
    const view = render(<OverviewPage />);
    await act(async () => {
      vi.advanceTimersByTime(60000);
    });
    expect(fetchMock).not.toHaveBeenCalled();
    hidden = false;
    await act(async () => {
      document.dispatchEvent(new Event('visibilitychange'));
    });
    expect(fetchMock).toHaveBeenCalledTimes(3);
    view.unmount();
    expect(signals.every((signal) => signal.aborted)).toBe(true);
  });
});
