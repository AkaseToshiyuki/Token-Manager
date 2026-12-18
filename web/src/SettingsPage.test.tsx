import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';
import SettingsPage from './SettingsPage';

vi.mock('./RetentionEditor', () => ({ default: () => null }));
vi.mock('./KeyPrefixEditor', () => ({ default: () => null }));
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  document.cookie = 'tm_admin_csrf=; Max-Age=0; Path=/';
});

it('saves the queue policy without resetting the other scheduler caps', async () => {
  document.cookie = 'tm_admin_csrf=csrf-token; Path=/; SameSite=Strict';
  const policy = {
    queue_on_key_limit: true,
    max_per_key: 16,
    timeout_seconds: 1800,
    update_seconds: 2,
    heartbeat_seconds: 10,
    show_eta: true,
  };
  let current = { revision: 2, max_queued: 100, max_queue_work: 9000, queue_policy: policy };
  const writes: unknown[] = [];
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    if (!url.endsWith('/scheduler')) return Response.json({});
    if (init.method === 'PUT') {
      const body = JSON.parse(String(init.body));
      writes.push(body);
      current = { ...body, revision: 3 };
    }
    return Response.json(current);
  });
  render(<SettingsPage />);
  const cap = await screen.findByLabelText('每个 Key 最多排队数');
  fireEvent.change(cap, { target: { value: '4' } });
  fireEvent.click(screen.getByLabelText('显示预计开始时间'));
  fireEvent.click(screen.getByRole('button', { name: '保存' }));
  await screen.findByText('已保存');
  expect(writes).toEqual([
    {
      revision: 2,
      max_queued: 100,
      max_queue_work: 9000,
      queue_policy: { ...policy, max_per_key: 4, show_eta: false },
    },
  ]);
});
