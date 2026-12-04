import { createContext, useContext, useEffect, useLayoutEffect, useRef, useState } from 'react';

export const refreshChoices = [1, 2, 5, 10, 30, 60] as const;
export const RefreshSeconds = createContext<number>(2);
export function useRefreshPreference() {
  const key = 'tokenmanager.refreshSeconds';
  const [seconds, setSeconds] = useState(() => {
    try {
      const n = Number(localStorage.getItem(key));
      return refreshChoices.some((v) => v === n) ? n : 2;
    } catch {
      return 2;
    }
  });
  function change(value: number) {
    if (!refreshChoices.some((v) => v === value)) return;
    setSeconds(value);
    try {
      localStorage.setItem(key, String(value));
    } catch {
      /* Memory-only preference. */
    }
  }
  return { seconds, change };
}
export function withSignal(signal: AbortSignal): typeof fetch {
  return (input, init) => fetch(input, { ...init, signal });
}

// Schedule the next read after the current read finishes; each mounted page owns its reads.
export function usePagePolling(
  load: (signal: AbortSignal, background: boolean) => Promise<unknown>,
  selection: unknown = 0,
  enabled = true,
  paused = false,
) {
  const seconds = useContext(RefreshSeconds);
  const latest = useRef(load);
  const pause = useRef(paused);
  const pending = useRef<AbortController>();
  const trigger = useRef<() => void>();
  useLayoutEffect(() => {
    latest.current = load;
    pause.current = paused;
    if (paused) pending.current?.abort();
  });
  useEffect(() => {
    if (!enabled) return;
    let disposed = false,
      loaded = false;
    let timer: number | undefined, active: AbortController | undefined;
    async function run() {
      if (disposed || document.hidden || active) return;
      window.clearTimeout(timer);
      if (pause.current) {
        timer = window.setTimeout(() => void run(), seconds * 1000);
        return;
      }
      const current = new AbortController();
      pending.current = current;
      active = current;
      const timeout = window.setTimeout(() => current.abort(), 30000);
      try {
        await latest.current(current.signal, loaded);
        if (!current.signal.aborted) loaded = true;
      } finally {
        window.clearTimeout(timeout);
        if (active === current) {
          active = undefined;
          if (!disposed && !document.hidden)
            timer = window.setTimeout(() => void run(), seconds * 1000);
        }
      }
    }
    function visibility() {
      window.clearTimeout(timer);
      if (document.hidden) {
        active?.abort();
        active = undefined;
      } else void run();
    }
    document.addEventListener('visibilitychange', visibility);
    trigger.current = () => void run();
    void run();
    return () => {
      trigger.current = undefined;
      disposed = true;
      window.clearTimeout(timer);
      active?.abort();
      document.removeEventListener('visibilitychange', visibility);
    };
  }, [seconds, selection, enabled]);
  return () => trigger.current?.();
}
