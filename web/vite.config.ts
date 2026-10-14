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
      '/healthz': 'http://127.0.0.1:9090',
      '/readyz': 'http://127.0.0.1:9090',
      '/api': 'http://127.0.0.1:9090',
    },
  },
  preview: { cors: false },
  test: {
    environment: 'jsdom',
    include: ['src/**/*.test.{ts,tsx}'],
  },
});
