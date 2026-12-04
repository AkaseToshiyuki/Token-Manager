import { act, cleanup, render } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';
import { RefreshSeconds, usePagePolling } from './pagePolling';

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.useRealTimers();
});
it('refreshes only the visible page, aborts superseded reads and serializes slow responses', async () => {
  vi.useFakeTimers();
  const calls: { page: string; signal: AbortSignal }[] = [];
  let finish: () => void = () => {};
  let slow = false;
  function Page({ id }: { id: string }) {
    usePagePolling(async (signal) => {
      calls.push({ page: id, signal });
      if (slow)
        await new Promise<void>((done) => {
          finish = done;
        });
    }, id);
    return null;
  }
  const view = render(<Page id="overview" />);
  await act(async () => {
    await vi.advanceTimersByTimeAsync(1999);
  });
  expect(calls).toHaveLength(1);
  await act(async () => {
    await vi.advanceTimersByTimeAsync(1);
  });
  expect(calls).toHaveLength(2);
  slow = true;
  view.rerender(
    <RefreshSeconds.Provider value={1}>
      <Page id="keys" />
    </RefreshSeconds.Provider>,
  );
  await act(async () => {
    await vi.advanceTimersByTimeAsync(5000);
  });
  expect(calls.map((v) => v.page)).toEqual(['overview', 'overview', 'keys']);
  await act(async () => {
    finish();
  });
  await act(async () => {
    await vi.advanceTimersByTimeAsync(1000);
  });
  expect(calls[calls.length - 1]?.page).toBe('keys');
  const last = calls[calls.length - 1]!;
  view.unmount();
  expect(last.signal.aborted).toBe(true);
});
