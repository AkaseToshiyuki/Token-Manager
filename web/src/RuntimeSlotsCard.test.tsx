import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import PerformanceCard from './PerformanceCard';
import RuntimeSlotsCard from './RuntimeSlotsCard';
import type { RuntimeInflightSnapshot } from './adminApi';

function snapshot(overrides?: {
  slotsTotal?: number;
  requests?: number;
  slotsUsed?: number;
  queue?: RuntimeInflightSnapshot['queue']['items'];
}): RuntimeInflightSnapshot {
  const slotsTotal = overrides?.slotsTotal ?? 4;
  const requests = Array.from({ length: overrides?.requests ?? 2 }, (_, index) => ({
    request_id: `r${index}`,
    api_key_id: `key-${index}`,
    api_key_name: `Key ${index}`,
    backend_id: 'backend-1',
    started_at: 1_700_000_000_000,
    elapsed_ms: 1_500,
    priority: 3,
    input_tokens: 120,
    input_observed: index === 0,
    output_tokens: 40 + index,
    first_token_ms: index === 0 ? 350 : null,
    output_tps_milli: index === 0 ? 12_500 : null,
  }));
  return {
    generated_at: 1_700_000_000_000,
    routes: [
      {
        logical_model_id: 'logical-1',
        route_name: 'glmlocal',
        slots_total: slotsTotal,
        slots_used: overrides?.slotsUsed ?? requests.length,
        requests,
      },
    ],
    queue: { items: overrides?.queue ?? [] },
  };
}

afterEach(() => {
  cleanup();
});

describe('RuntimeSlotsCard', () => {
  it('渲染在途数据行并为未占用槽位显示灰字未使用行', () => {
    render(
      <RuntimeSlotsCard
        snapshot={snapshot({ slotsTotal: 1024, slotsUsed: 3, requests: 2 })}
        onReorder={vi.fn()}
      />,
    );
    // 有 3 个租约，其中 2 个已有请求明细。
    expect(screen.getAllByText('glmlocal')).toHaveLength(3);
    expect(screen.getByText('未使用 × 1,021')).toBeTruthy();
    expect(screen.getByText('~120')).toBeTruthy();
    expect(screen.getByText('41')).toBeTruthy();
    expect(screen.getByText('350 ms')).toBeTruthy();
    expect(screen.getByText('12.5 tok/s')).toBeTruthy();
  });

  it('区分未上报和实测为零的输出', () => {
    const data = snapshot();
    for (const row of data.routes[0].requests) row.output_tokens = 0;
    render(<RuntimeSlotsCard snapshot={data} onReorder={vi.fn()} />);
    expect(screen.getByText('Key 0').closest('tr')?.cells[3].textContent).toBe('0');
    expect(screen.getByText('Key 1').closest('tr')?.cells[3].textContent).toBe('—');
  });

  it('无排队时显示无等待队列空态', () => {
    render(<RuntimeSlotsCard snapshot={snapshot()} onReorder={vi.fn()} />);
    expect(screen.getByText('无等待队列')).toBeTruthy();
  });

  it('排队行展示等待时间与按可重排标志禁用的上下箭头', () => {
    const queue = [
      {
        request_id: 'q1',
        api_key_id: 'key-a',
        api_key_name: 'Alpha',
        logical_model_id: 'logical-1',
        route_name: 'glmlocal',
        priority: 3,
        waited_ms: 65_000,
        position: 1,
        reason: 'key_concurrency' as const,
        estimated_start_at: 1800000000000,
        can_move_up: false,
        can_move_down: true,
      },
      {
        request_id: 'q2',
        api_key_id: 'key-b',
        api_key_name: 'Beta',
        logical_model_id: 'logical-1',
        route_name: 'glmlocal',
        priority: 3,
        waited_ms: 5_000,
        can_move_up: true,
        can_move_down: false,
      },
    ];
    render(<RuntimeSlotsCard snapshot={snapshot({ queue })} onReorder={vi.fn()} />);
    expect(screen.queryByText('无等待队列')).toBeNull();
    expect(screen.getByText('1 分 5 秒')).toBeTruthy();
    expect(screen.getByText('第 1 位')).toBeTruthy();
    expect(screen.getByText('Key 并发已满')).toBeTruthy();
    expect(
      screen.getByText(new Date(1800000000000).toLocaleTimeString('zh-CN', { hour12: false })),
    ).toBeTruthy();
    // 排队行必须标注所属逻辑路由，避免与其它路由的等待者混淆。
    expect(screen.getAllByText('glmlocal').length).toBeGreaterThanOrEqual(1);
    expect((screen.getByLabelText('上移 Alpha') as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByLabelText('下移 Alpha') as HTMLButtonElement).disabled).toBe(false);
    expect((screen.getByLabelText('上移 Beta') as HTMLButtonElement).disabled).toBe(false);
    expect((screen.getByLabelText('下移 Beta') as HTMLButtonElement).disabled).toBe(true);
  });

  it('点击箭头调用 reorder 并在失败时显示错误', async () => {
    const onReorder = vi.fn().mockRejectedValue(new Error('queue_reorder_conflict'));
    const queue = [
      {
        request_id: 'q1',
        api_key_id: 'key-a',
        api_key_name: 'Alpha',
        logical_model_id: 'logical-1',
        route_name: 'glmlocal',
        priority: 3,
        waited_ms: 500,
        can_move_up: false,
        can_move_down: true,
      },
    ];
    render(<RuntimeSlotsCard snapshot={snapshot({ queue })} onReorder={onReorder} />);
    fireEvent.click(screen.getByLabelText('下移 Alpha'));
    await waitFor(() => expect(onReorder).toHaveBeenCalledWith('q1', 'down'));
    expect(await screen.findByRole('alert')).toBeTruthy();
  });

  it('快照缺失时渲染等待数据占位', () => {
    render(<RuntimeSlotsCard snapshot={null} onReorder={vi.fn()} />);
    expect(screen.getAllByText('等待数据')).toHaveLength(2);
    expect(screen.queryByText('无等待队列')).toBeNull();
  });

  it('卡片外壳与性能监测卡片复用同一批类，保证同款容器内边距与标题样式', () => {
    const performance = render(<PerformanceCard snapshot={null} />);
    const runtime = render(<RuntimeSlotsCard snapshot={null} onReorder={vi.fn()} />);
    const performanceRoot = performance.container.firstElementChild as HTMLElement;
    const runtimeRoot = runtime.container.firstElementChild as HTMLElement;
    // 同一类 = 同一外观：运行时卡根节点必须包含性能卡根节点的全部外壳类
    // （panel + performance-card），标题层同为 panel__heading。
    expect(runtimeRoot.className).toBe(performanceRoot.className + ' runtime-slots');
    expect(runtimeRoot.className).toContain('panel');
    expect(runtimeRoot.className).toContain('performance-card');
    const headingClasses = (element: HTMLElement) =>
      element.querySelector('.panel__heading')?.className ?? '';
    expect(headingClasses(runtimeRoot)).toBe(headingClasses(performanceRoot));
  });
});
