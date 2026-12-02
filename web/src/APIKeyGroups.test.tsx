import { cleanup, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import APIKeyGroups from './APIKeyGroups';
import type { APIKeyGroup, APIKeyResource } from './adminApi';

const key = { id: 'key-1', name: 'Test Key' } as APIKeyResource;
const initialGroup: APIKeyGroup = {
  id: 'group-1',
  name: 'Team',
  revision: 1,
  member_ids: [],
  created_at: 1000,
  updated_at: 1000,
};
const response = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
beforeEach(() => {
  document.cookie = 'tm_admin_csrf=csrf-test; Path=/';
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it('creates a group, saves members and applies only selected limit fields with CSRF and revision', async () => {
  const user = userEvent.setup();
  let groups: APIKeyGroup[] = [];
  const writes: { url: string; body: Record<string, unknown>; method: string }[] = [];
  const fetcher = vi.fn(async (url: string, init?: RequestInit) => {
    if (init?.method === 'GET') return response({ items: groups });
    expect(new Headers(init?.headers).get('X-CSRF-Token')).toBe('csrf-test');
    const body = JSON.parse(String(init?.body));
    writes.push({ url, body, method: init?.method ?? '' });
    if (init?.method === 'POST') {
      groups = [{ ...initialGroup, name: body.name }];
      return response(groups[0], 201);
    }
    if (url.endsWith('/members'))
      groups = [{ ...groups[0], member_ids: body.member_ids, revision: groups[0].revision + 1 }];
    if (url.endsWith('/limits')) groups = [{ ...groups[0], revision: groups[0].revision + 1 }];
    return response(groups[0]);
  });
  vi.stubGlobal('fetch', fetcher);
  const onChanged = vi.fn(async () => {});
  const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true);
  render(<APIKeyGroups keys={[key]} onChanged={onChanged} />);
  expect(fetcher).not.toHaveBeenCalled();
  await user.click(screen.getByRole('button', { name: '管理分组' }));
  await waitFor(() =>
    expect((screen.getByLabelText('新分组名称') as HTMLInputElement).disabled).toBe(false),
  );
  await user.type(screen.getByLabelText('新分组名称'), 'Team');
  await user.click(screen.getByRole('button', { name: '创建分组' }));
  await user.click(await screen.findByRole('checkbox', { name: 'Test Key' }));
  await user.click(screen.getByRole('button', { name: '保存成员' }));
  await waitFor(() => expect(screen.getByText('Team · 1 个 Key')).toBeTruthy());
  await user.selectOptions(screen.getByLabelText('最大并发'), 'set');
  await user.type(screen.getByLabelText('最大并发数值'), '4');
  await user.selectOptions(screen.getByLabelText('每分钟请求'), 'set');
  await user.type(screen.getByLabelText('每分钟请求数值'), '60');
  await user.selectOptions(screen.getByLabelText('每日 Token'), 'clear');
  await user.click(screen.getByRole('button', { name: '应用到已保存成员' }));
  await waitFor(() => expect(onChanged).toHaveBeenCalledTimes(3));
  expect(writes[2]).toEqual({
    url: '/api/admin/v1/api-key-groups/group-1/limits',
    method: 'PATCH',
    body: {
      revision: 2,
      limits: { max_concurrency: 4, requests_per_minute: 60, daily_token_limit: null },
    },
  });
  expect(confirm.mock.calls[0][0]).toContain('1 个 Key');
});

it('blocks invalid limits, respects cancellation and refreshes on revision conflict', async () => {
  const user = userEvent.setup();
  let current = { ...initialGroup, member_ids: [key.id] };
  let patches = 0;
  vi.stubGlobal(
    'fetch',
    vi.fn(async (_url: string, init?: RequestInit) => {
      if (init?.method === 'GET') return response({ items: [current] });
      patches++;
      current = { ...current, revision: 2 };
      return response({ error: { code: 'revision_conflict', message: 'changed' } }, 409);
    }),
  );
  const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
  render(<APIKeyGroups keys={[key]} onChanged={async () => {}} />);
  await user.click(screen.getByRole('button', { name: '管理分组' }));
  await screen.findByText('Team · 1 个 Key');
  await user.selectOptions(screen.getByLabelText('最大并发'), 'set');
  await user.type(screen.getByLabelText('最大并发数值'), '0');
  await user.click(screen.getByRole('button', { name: '应用到已保存成员' }));
  expect(screen.getByRole('alert').textContent).toContain('正整数');
  expect(patches).toBe(0);
  await user.clear(screen.getByLabelText('最大并发数值'));
  await user.type(screen.getByLabelText('最大并发数值'), '2');
  await user.click(screen.getByRole('button', { name: '应用到已保存成员' }));
  expect(patches).toBe(0);
  confirm.mockReturnValue(true);
  await user.click(screen.getByRole('button', { name: '应用到已保存成员' }));
  await waitFor(() => expect(patches).toBe(1));
  await waitFor(() =>
    expect((screen.getByLabelText('最大并发') as HTMLSelectElement).value).toBe('keep'),
  );
  expect(screen.getByRole('alert')).toBeTruthy();
});
