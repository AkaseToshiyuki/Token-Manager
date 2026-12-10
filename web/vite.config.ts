import react from '@vitejs/plugin-react';
import type { IncomingMessage, ServerResponse } from 'node:http';
import { isIP } from 'node:net';
import type { Plugin } from 'vite';
import { defineConfig } from 'vitest/config';

// A DNS name controlled by another origin must not become same-origin with
// local source files through rebinding. Literal IP access and localhost remain
// available for normal local development; this applies before proxy/transform.
function guardDevelopmentHost(
  request: IncomingMessage,
  response: ServerResponse,
  next: () => void,
) {
  const host = request.headers.host ?? '';
  let allowed = false;
  try {
    if (host && !/[@/\\?#,]/.test(host)) {
      const hostname = new URL(`http://${host}`).hostname;
      allowed = hostname === 'localhost' || isIP(hostname.replace(/^\[|\]$/g, '')) !== 0;
    }
  } catch {
    // Malformed hosts never select source or proxy handlers.
  }
  if (!allowed) {
    response.writeHead(403, { 'Content-Type': 'text/plain; charset=utf-8' });
    response.end('Untrusted development host');
    return;
  }
  next();
}

const localHostGuard: Plugin = {
  name: 'tokenmanager-development-host',
  configureServer(server) {
    server.middlewares.use(guardDevelopmentHost);
  },
  configurePreviewServer(server) {
    server.middlewares.use(guardDevelopmentHost);
  },
};

const adminProxyURL = process.env.TOKENMANAGER_DEV_ADMIN_URL || 'http://127.0.0.1:9090';
const parsedProxyURL = new URL(adminProxyURL);
if (
  parsedProxyURL.protocol !== 'http:' ||
  parsedProxyURL.username ||
  parsedProxyURL.password ||
  parsedProxyURL.search ||
  parsedProxyURL.hash ||
  parsedProxyURL.pathname !== '/'
) {
  throw new Error('TOKENMANAGER_DEV_ADMIN_URL must be an HTTP origin without credentials or paths');
}

export default defineConfig({
  plugins: [localHostGuard, react()],
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    assetsDir: 'assets',
  },
  server: {
    cors: false,
    host: '127.0.0.1',
    port: 5173,
    proxy: {
      '/healthz': adminProxyURL,
      '/readyz': adminProxyURL,
      '/api': adminProxyURL,
    },
  },
  preview: { cors: false },
  test: {
    environment: 'jsdom',
    // jsdom 25 + Node 26 缺 window.localStorage/sessionStorage，测试环境
    // 固有限制；setup 内按需补齐（CI 的 Node 版本本就正常）。
    setupFiles: ['./src/test-setup.ts'],
    include: ['src/**/*.test.{ts,tsx}'],
  },
});
