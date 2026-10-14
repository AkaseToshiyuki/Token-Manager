import assert from 'node:assert/strict';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { createServer, preview } from 'vite';

const root = fileURLToPath(new URL('.', import.meta.url));
const configFile = join(root, 'vite.config.ts');

test('development source is available to same-origin clients without cross-origin permission', async () => {
  const server = await createServer({
    root,
    configFile,
    logLevel: 'silent',
    optimizeDeps: { noDiscovery: true, include: [] },
    server: { host: '127.0.0.1', port: 0, hmr: false },
  });
  try {
    await server.listen();
    const port = server.httpServer.address().port;
    const url = `http://127.0.0.1:${port}/src/navigation.ts`;
    const sameOrigin = await fetch(url);
    assert.equal(sameOrigin.status, 200);
    assert.match(await sameOrigin.text(), /export/);
    for (const method of ['GET', 'OPTIONS']) {
      const response = await fetch(url, {
        method,
        headers: { Origin: 'https://untrusted.invalid' },
      });
      assert.equal(response.headers.get('access-control-allow-origin'), null);
      await response.text();
    }
  } finally {
    await server.close();
  }
});

test('preview also denies cross-origin response reads', async () => {
  const directory = await mkdtemp(join(tmpdir(), 'tokenmanager-preview-'));
  await writeFile(join(directory, 'index.html'), '<p>Synthetic preview fixture</p>');
  let server;
  try {
    server = await preview({
      root,
      configFile,
      logLevel: 'silent',
      build: { outDir: directory },
      preview: { host: '127.0.0.1', port: 0 },
    });
    const port = server.httpServer.address().port;
    const response = await fetch(`http://127.0.0.1:${port}/`, {
      headers: { Origin: 'https://untrusted.invalid' },
    });
    assert.equal(response.status, 200);
    assert.equal(response.headers.get('access-control-allow-origin'), null);
    await response.text();
  } finally {
    if (server) await new Promise((resolve) => server.httpServer.close(resolve));
    await rm(directory, { recursive: true, force: true });
  }
});
