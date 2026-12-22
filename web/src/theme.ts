import { useLayoutEffect, useState } from 'react';

const key = 'tokenmanager.theme';
type Theme = 'light' | 'dark';
function preference(): Theme | null {
  try {
    const value = localStorage.getItem(key);
    if (value === 'dark' || value === 'light') return value;
  } catch {
    /* Session-only preference when storage is unavailable. */
  }
  return null;
}
export function useTheme() {
  const [choice, setChoice] = useState(preference);
  const [dark, setDark] = useState(
    () => window.matchMedia?.('(prefers-color-scheme: dark)').matches ?? false,
  );
  const theme = choice ?? (dark ? 'dark' : 'light');
  useLayoutEffect(() => {
    document.documentElement.dataset.theme = theme;
    document
      .querySelector('meta[name="theme-color"]')
      ?.setAttribute('content', theme === 'dark' ? '#12171e' : '#f7f8fa');
  }, [theme]);
  useLayoutEffect(() => {
    if (choice) return;
    const media = window.matchMedia?.('(prefers-color-scheme: dark)');
    if (!media) return;
    const sync = () => setDark(media.matches);
    sync();
    media.addEventListener?.('change', sync);
    return () => media.removeEventListener?.('change', sync);
  }, [choice]);
  return {
    theme,
    toggle() {
      const next = theme === 'dark' ? 'light' : 'dark';
      setChoice(next);
      try {
        localStorage.setItem(key, next);
      } catch {
        /* Keep the in-memory selection. */
      }
    },
  };
}
