// jsdom 25 在 Node 26 下不提供 window.localStorage（访问即抛
// "not implemented"），本机 vitest 因此全量失败；CI 的 Node 版本不受
// 影响。此 setup 提供最小可用实现（内存 Map 存取），仅为环境兜底，
// 不改变任何被测行为。
import { beforeEach } from 'vitest';

const store = new Map<string, string>();
const polyfill = {
  getItem: (key: string) => (store.has(key) ? store.get(key)! : null),
  setItem: (key: string, value: string) => void store.set(key, String(value)),
  removeItem: (key: string) => void store.delete(key),
  clear: () => void store.clear(),
  key: (index: number) => Array.from(store.keys())[index] ?? null,
  get length() {
    return store.size;
  },
};

beforeEach(() => {
  store.clear();
  try {
    window.localStorage.clear();
  } catch {
    Object.defineProperty(window, 'localStorage', {
      configurable: true,
      value: polyfill,
    });
  }
});
