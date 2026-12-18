import { cleanup, render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, expect, it, vi } from 'vitest';
import KeyPrefixEditor from './KeyPrefixEditor';

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  document.cookie = 'tm_admin_csrf=; Max-Age=0; Path=/';
});

it('validates and saves the prefix with its current revision', async () => {
  document.cookie = 'tm_admin_csrf=csrf-token; Path=/; SameSite=Strict';
  let current = { prefix: 'xulabtokenplan', revision: 3 };
  const writes: unknown[] = [];
  vi.stubGlobal('fetch', async (_url: string, init: RequestInit) => {
    if (init.method === 'PUT') {
      const body = JSON.parse(String(init.body));
      writes.push(body);
      current = { prefix: body.prefix, revision: 4 };
    }
    return Response.json(current);
  });
  const user = userEvent.setup();
  render(<KeyPrefixEditor />);
  const field = await screen.findByDisplayValue('xulabtokenplan');
  const save = screen.getByRole('button', { name: '保存前缀' });
  await user.clear(field);
  await user.type(field, 'bad-key');
  expect(save.hasAttribute('disabled')).toBe(true);
  await user.clear(field);
  await user.type(field, 'Lab_42');
  await user.click(save);
  await screen.findByText('已保存');
  expect(writes).toEqual([{ prefix: 'Lab_42', revision: 3 }]);
  expect(save.hasAttribute('disabled')).toBe(true);
});
