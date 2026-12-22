import { cleanup, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, expect, it, vi } from 'vitest';
import BillingPage from './BillingPage';

const to = Date.parse('2026-12-22T08:30:00+08:00');
const from = Date.parse('2026-09-07T00:00:00+08:00');
const row = {
  hour: Date.parse('2026-12-21T08:00:00+08:00'),
  requests: 1,
  window_days: 1,
  input_tokens: 60,
  cached_input_tokens: 40,
  output_tokens: 20,
  currency: 'CNY',
  cached_input_micros: '25000',
  input_micros: '100000',
  output_micros: '300000',
};
const hours = [
  row,
  { ...row, window_days: 30, currency: 'USD' },
  {
    ...row,
    hour: to - 1800000,
    currency: '',
    cached_input_micros: '0',
    input_micros: '0',
    output_micros: '0',
  },
  { ...row, hour: from, window_days: 112 },
];
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  history.replaceState(null, '', '/');
});

it('loads only the selected key, keeps rolling edges and currencies separate, and drills into each Beijing day', async () => {
  const requests: string[] = [];
  vi.stubGlobal('fetch', async (input: RequestInfo | URL) => {
    const url = String(input);
    if (url.includes('/billing-insights')) {
      requests.push(url);
      return Response.json({
        from,
        to,
        hours: url.endsWith('first') ? hours : [],
        requests_24h: 3,
        metered_24h: 2,
        succeeded_24h: 2,
      });
    }
    return Response.json({
      items: url.endsWith('/billing-subjects')
        ? ['second', 'first'].map((id) => ({
            id,
            last_usage_at: id === 'first' ? to : from,
            name: id,
            prefix: 'demo',
            status: 'active',
          }))
        : [],
    });
  });
  const user = userEvent.setup();
  render(<BillingPage />);
  const filter = await screen.findByLabelText('账单筛选');
  await within(filter).findByText('second');
  expect((filter as HTMLSelectElement).value).toBe('first');
  const today = await screen.findByRole('article', { name: '近 24 小时' });
  expect(requests).toEqual(['/api/admin/v1/billing-insights?api_key_id=first']);
  expect(within(today).getByText('160')).toBeTruthy();
  expect(within(today).getByText('CNY 0.40')).toBeTruthy();
  expect(document.body.textContent).not.toContain('未计价');
  expect(today.textContent).not.toContain('USD');
  const month = screen.getByRole('article', { name: '近 30 天' });
  expect(within(month).getByText('240')).toBeTruthy();
  expect(within(month).getByText('USD 0.40')).toBeTruthy();
  const cell = screen.getByRole('button', { name: '2026-12-21 · 160 Token' });
  await user.hover(cell);
  const tip = screen.getByRole('tooltip');
  expect(tip.textContent).toContain('输入命中 80');
  expect(tip.textContent).toContain('输入未命中 40');
  expect(tip.textContent).toContain('命中金额 0.025');
  expect(tip.textContent).toContain('未命中金额 0.075');
  expect(tip.textContent).toContain('CNY 0.40');
  expect(tip.textContent).toContain('USD 0.40');
  await user.unhover(cell);
  expect(screen.queryByRole('tooltip')).toBeNull();
  await user.selectOptions(screen.getByLabelText('热图指标'), 'USD');
  expect(
    screen.getByRole('button', { name: '2026-12-22 · 80 Token' }).getAttribute('data-level'),
  ).toBe('0');
  await user.click(cell);
  const plots = document.querySelectorAll('.bill-columns');
  expect(plots).toHaveLength(3);
  expect(plots[0].children).toHaveLength(24);
  expect(plots[0].children[8].querySelector('i')?.style.height).toBe('25%');
  expect(plots[1].children[8].querySelector('i')?.style.height).toBe('75%');
  expect(plots[0].children[8].querySelector<HTMLElement>('.stack-hit')?.style.height).toBe('50%');
  expect(plots[1].children[8].querySelector<HTMLElement>('.stack-miss')?.style.height).toBe(
    '18.75%',
  );
  await user.click(screen.getByRole('button', { name: '输入命中' }));
  await user.click(screen.getByRole('button', { name: '输入未命中' }));
  expect(plots[1].children[8].querySelector('i')?.style.height).toBe('100%');
  await user.click(screen.getByRole('button', { name: '返回近 24 小时' }));
  await user.selectOptions(filter, 'second');
  await screen.findByText('暂无用量', { selector: 'p' });
  expect(screen.queryByText('USD 0.40')).toBeNull();
  expect(screen.queryByText('CNY 0.40')).toBeNull();
  expect(requests).toHaveLength(2);
});
