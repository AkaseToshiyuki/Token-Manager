import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import App from './App';
import { pageHref, resolvePage } from './navigation';

describe('navigation', () => {
  it('resolves valid hash routes and falls back to overview', () => {
    expect(resolvePage('#/setup')).toBe('setup');
    expect(resolvePage('#/backends?filter=healthy')).toBe('backends');
    expect(resolvePage('#/not-a-page')).toBe('overview');
    expect(resolvePage('')).toBe('overview');
  });

  it('builds stable hash links for an embedded SPA', () => {
    expect(pageHref('overview')).toBe('#/overview');
    expect(pageHref('settings')).toBe('#/settings');
  });
});

describe('App', () => {
  it('renders a truthful first-run overview without invented metrics', () => {
    const html = renderToStaticMarkup(<App />);

    expect(html).toContain('把本地推理服务');
    expect(html).toContain('系统尚未初始化');
    expect(html).toContain('尚无计量数据');
    expect(html).toContain('规划');
  });
});
