import test from 'node:test';
import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { readQueue } from './queue_watch.mjs';
test('queue watcher uses listener credentials and renders only queue metadata', async (t) => {
  const s = createServer((req, res) => {
    assert.equal(req.url, '/v1/queue');
    assert.ok(
      req.headers.authorization === 'Bearer fixture' ||
        (req.headers['x-api-key'] === 'fixture' &&
          req.headers['anthropic-version'] === '2023-06-01'),
    );
    res.end(
      JSON.stringify({
        items: [
          {
            ticket: 'ABCDEFGH123',
            reason: 'backend_capacity',
            position: 3,
            estimated_start_at: null,
          },
        ],
      }),
    );
  });
  await new Promise((resolve) => s.listen(0, '127.0.0.1', resolve));
  t.after(() => s.close());
  for (const protocol of ['openai', 'claude']) {
    const rows = await readQueue(
      'http://127.0.0.1:' + s.address().port + '/v1',
      'fixture',
      protocol,
    );
    assert.deepEqual(rows, ['ABCDEFGH · 后端槽位已满 · 第 3 位 · 预计开始 —']);
  }
  await assert.rejects(readQueue('http://example.org/v1', 'fixture'));
});
