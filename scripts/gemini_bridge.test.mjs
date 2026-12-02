// Local loopback only; no production credentials, models or generation.
import test from 'node:test';
import assert from 'node:assert/strict';
import http from 'node:http';
import { once } from 'node:events';
import { createGeminiBridge, listenGeminiBridge } from './gemini_bridge.mjs';

const key = 'synthetic-test-key';
const model = 'team/coder:local';
const path = '/v1beta/models/' + model;
const textDoc = { contents: [{ role: 'user', parts: [{ text: 'fixture' }] }] };
const getHeaders = { 'x-goog-api-key': key };
const headers = { ...getHeaders, 'content-type': 'application/json' };
const post = (base, p, doc = textDoc, extra = {}) =>
  fetch(base + p, { method: 'POST', headers, body: JSON.stringify(doc), ...extra });
function replyJSON(res, doc, status = 200) {
  res.writeHead(status, { 'content-type': 'application/json' });
  res.end(JSON.stringify(doc));
}
function packet(delta, finish = null) {
  return { model, choices: [{ index: 0, delta, finish_reason: finish }] };
}
const wire = (p) => 'data: ' + JSON.stringify(p) + '\r\n\r\n';
function deferred() {
  let resolve;
  const promise = new Promise((r) => {
    resolve = r;
  });
  return { promise, resolve };
}
async function within(promise) {
  const timeout = AbortSignal.timeout(2000);
  return Promise.race([
    promise,
    once(timeout, 'abort').then(() => {
      throw Error('test timeout');
    }),
  ]);
}
async function upstream(t, handler) {
  const s = http.createServer((req, res) => {
    Promise.resolve(handler(req, res)).catch(() => res.destroy());
  });
  s.listen(0, '127.0.0.1');
  await once(s, 'listening');
  t.after(async () => {
    s.closeAllConnections();
    await new Promise((resolve) => s.close(resolve));
  });
  return 'http://127.0.0.1:' + s.address().port;
}
async function fixture(t, handler, configure = () => {}) {
  const target = await upstream(t, handler);
  const bridge = createGeminiBridge({ upstream: target + '/v1/' });
  configure(bridge);
  const port = await listenGeminiBridge(bridge, 0);
  t.after(async () => {
    bridge.closeAllConnections();
    await new Promise((resolve) => bridge.close(resolve));
  });
  return 'http://127.0.0.1:' + port;
}
async function read(req) {
  const b = [];
  for await (const c of req) b.push(c);
  return JSON.parse(Buffer.concat(b).toString());
}
function raw(base, path, h) {
  return new Promise((resolve, reject) => {
    const r = http.get(base + path, { headers: h }, (res) => {
      res.resume();
      res.once('end', () => resolve(res.statusCode));
    });
    r.on('error', reject);
  });
}

test('only the configured gateway root and TLS or loopback HTTP can be selected', () => {
  for (const u of [
    'http://example.invalid/v1',
    'https://u:p@example.invalid',
    'https://@example.invalid',
    'https://example.invalid/?a=b',
    'https://example.invalid#x',
    'https://example.invalid/path',
    'http://127.0.0.1:2\\@bad',
    'file:///tmp/a',
    'ftp://localhost',
    'http://localhost:42/v1/../v1',
  ])
    assert.throws(() => createGeminiBridge({ upstream: u }));
  for (const u of [
    'http://127.0.0.1:9091',
    'http://localhost:9091/v1/',
    'http://[::1]:9091/v1',
    'https://gateway.invalid/v1',
  ])
    assert.doesNotThrow(() => createGeminiBridge({ upstream: u }));
});

test('list/get uses authorized upstream catalog, real window only and per-request isolated credentials', async (t) => {
  const observed = [];
  const base = await fixture(t, (req, res) => {
    observed.push({ path: req.url, headers: req.headers, method: req.method });
    const data =
      req.headers.authorization === 'Bearer ' + key
        ? [{ id: model, context_length: 8192 }, { id: 'minimal' }]
        : [];
    replyJSON(res, { object: 'list', data });
  });
  const result = await fetch(base + '/v1beta/models?pageSize=1', {
    headers: {
      ...getHeaders,
      cookie: 'private',
      authorization: 'Bearer unrelated',
      'x-test': 'do-not-forward',
    },
  });
  assert.equal(result.headers.get('cache-control'), 'no-store');
  assert.deepEqual(await result.json(), {
    models: [
      {
        name: 'models/' + model,
        displayName: model,
        baseModelId: model,
        supportedGenerationMethods: ['generateContent', 'streamGenerateContent'],
        inputTokenLimit: 8192,
      },
    ],
    nextPageToken: 'offset-1',
  });
  const second = await fetch(base + '/v1beta/models?pageToken=offset-1', { headers: getHeaders });
  const [minimal] = (await second.json()).models;
  assert.equal(minimal.name, 'models/minimal');
  assert.ok(!('inputTokenLimit' in minimal) && !('outputTokenLimit' in minimal));
  assert.equal((await fetch(base + path, { headers: getHeaders })).status, 200);
  assert.equal(
    (await fetch(base + path, { headers: { 'x-goog-api-key': 'no-grants' } })).status,
    404,
  );
  for (const entry of observed) {
    assert.equal(entry.method, 'GET');
    assert.equal(entry.path, '/v1/models');
    for (const k of ['cookie', 'x-goog-api-key', 'x-test'])
      assert.equal(entry.headers[k], undefined);
  }
  assert.equal(observed[0].headers.authorization, 'Bearer ' + key);
});

test('invalid Host, Origin, authorization, unsupported operations, invalid paths/bodies never reach upstream', async (t) => {
  let calls = 0;
  const base = await fixture(t, (_, res) => {
    calls++;
    replyJSON(res, {});
  });
  for (const [query, expected] of [
    ['?key=' + key, 400],
    ['?alt=sse&key=' + key, 400],
    ['?pageSize=1&pageSize=2', 400],
  ]) {
    assert.equal(
      (await fetch(base + '/v1beta/models' + query, { headers: getHeaders })).status,
      expected,
    );
  }
  for (const host of ['not-loopback.invalid:8765', '127.0.0.1:1'])
    assert.equal(await raw(base, '/v1beta/models', { ...getHeaders, host }), 403);
  assert.equal(await raw(base, '/v1beta/models', { ...getHeaders, origin: base }), 403);
  assert.equal(await raw(base, '/v1beta/models', { 'x-goog-api-key': ['one', 'two'] }), 401);
  assert.equal(
    (
      await fetch(base + '/v1beta/models', {
        headers: { authorization: 'Bearer ' + key, cookie: 'fixture' },
      })
    ).status,
    401,
  );
  assert.equal((await post(base, path + ':countTokens')).status, 501);
  for (const invalid of ['/v1/models', '/v1beta/trainingModels', '/v1beta/models/unknown:predict'])
    assert.equal((await post(base, invalid)).status, 404);
  for (const invalid of [
    '/v1beta/models/bad%5cpath:generateContent',
    '/v1beta/models/id%3fkey%3dabc:generateContent',
  ])
    assert.equal((await post(base, invalid)).status, 400);
  assert.equal((await fetch(base + path, { method: 'DELETE', headers: getHeaders })).status, 405);
  assert.equal(
    (
      await post(base, path + ':generateContent', textDoc, {
        headers: { ...getHeaders, 'content-type': 'text/plain' },
      })
    ).status,
    415,
  );
  assert.equal(
    (
      await post(base, path + ':generateContent', textDoc, {
        body: '{"contents":[],"contents":[]}',
      })
    ).status,
    400,
  );
  assert.equal(
    (await post(base, path + ':generateContent', textDoc, { body: ' '.repeat(1024 * 1024 + 1) }))
      .status,
    413,
  );
  assert.equal(
    (
      await post(base, path + ':generateContent', {
        contents: [{ parts: [{ functionResponse: { name: 'unpaired', response: {} } }] }],
      })
    ).status,
    400,
  );
  assert.equal(calls, 0);
});

test('JSON generateContent translates tool history and exact usage; never forwards a Gemini credential header or arbitrary fields', async (t) => {
  const seen = [];
  const base = await fixture(t, async (req, res) => {
    seen.push({ headers: req.headers, path: req.url, body: await read(req) });
    replyJSON(res, {
      model,
      choices: [
        {
          index: 0,
          message: {
            role: 'assistant',
            content: 'result',
            tool_calls: [
              { id: 'c2', type: 'function', function: { name: 'lookup', arguments: '{"x":3}' } },
            ],
          },
          finish_reason: 'tool_calls',
        },
      ],
      usage: { prompt_tokens: 3, completion_tokens: 2, total_tokens: 5 },
    });
  });
  const doc = {
    contents: [
      { role: 'user', parts: [{ text: 'fixture' }] },
      { role: 'model', parts: [{ functionCall: { id: 'c1', name: 'lookup', args: { x: 1 } } }] },
      {
        role: 'user',
        parts: [{ functionResponse: { id: 'c1', name: 'lookup', response: { value: 2 } } }],
      },
    ],
    tools: [
      {
        functionDeclarations: [
          {
            name: 'lookup',
            parameters: { type: 'OBJECT', properties: { x: { type: 'INTEGER' } } },
          },
        ],
      },
    ],
  };
  const result = await post(base, path + ':generateContent', doc);
  assert.equal(result.status, 200);
  const out = await result.json();
  assert.deepEqual(out.candidates[0].content.parts, [
    { text: 'result' },
    { functionCall: { id: 'c2', name: 'lookup', args: { x: 3 } } },
  ]);
  assert.equal(out.candidates[0].finishReason, 'STOP');
  assert.deepEqual(out.usageMetadata, {
    promptTokenCount: 3,
    candidatesTokenCount: 2,
    totalTokenCount: 5,
  });
  assert.equal(seen[0].path, '/v1/chat/completions');
  const b = seen[0].body;
  assert.equal(b.model, model);
  assert.equal(b.stream, false);
  assert.equal(b.messages[2].role, 'tool');
  assert.equal(b.messages[2].tool_call_id, 'c1');
  assert.equal(b.tools[0].function.parameters.properties.x.type, 'integer');
  assert.equal(seen[0].headers['x-goog-api-key'], undefined);
});

test('SSE propagates first text early, handles event boundaries, tool fragments and post-finish usage before a single STOP', async (t) => {
  const gate = deferred();
  t.after(() => gate.resolve());
  const base = await fixture(t, async (req, res) => {
    const b = await read(req);
    assert.deepEqual(b.stream_options, { include_usage: true });
    res.writeHead(200, { 'content-type': 'text/event-stream' });
    const bytes = Buffer.from('\ufeff: comment\r\n\r\n' + wire(packet({ content: '编程' })));
    for (const byte of bytes) res.write(Buffer.from([byte]));
    await gate.promise;
    res.write(
      wire(
        packet({
          tool_calls: [
            {
              index: 0,
              id: 'tool1',
              type: 'function',
              function: { name: 'lookup', arguments: '{"x":' },
            },
          ],
        }),
      ),
    );
    res.write(wire(packet({ tool_calls: [{ index: 0, function: { arguments: '42}' } }] })));
    res.write(wire(packet({}, 'tool_calls')));
    res.write(
      'data: {"choices":[],\r\ndata: "usage":{"prompt_tokens":8,"completion_tokens":3,"total_tokens":11}}\r\n\r\n',
    );
    res.end('data: [DONE]\r\n\r\n');
  });
  const result = await within(post(base, path + ':streamGenerateContent?alt=sse'));
  const reader = result.body.getReader(),
    dec = new TextDecoder();
  const first = dec.decode((await within(reader.read())).value);
  assert.ok(first.includes('编程') && !first.includes('finishReason'));
  gate.resolve();
  let text = first;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    text += dec.decode(value);
  }
  const out = text
    .trim()
    .split('\n\n')
    .map((line) => JSON.parse(line.slice(6)));
  assert.equal(out.length, 2);
  assert.deepEqual(out[1].candidates[0].content.parts, [
    { functionCall: { id: 'tool1', name: 'lookup', args: { x: 42 } } },
  ]);
  assert.equal(out[1].candidates[0].finishReason, 'STOP');
  assert.equal(out[1].usageMetadata.totalTokenCount, 11);
  assert.ok(!text.includes('[DONE]'));
});

test('a late error or premature EOF cannot turn a provisional stop into success', async (t) => {
  for (const tail of [
    '',
    'data: {"error":{"message":"private details"}}\n\n',
    'data: []\n\n',
    'data: ' + 'x'.repeat(1024 * 1024 + 1) + '\n\n',
  ]) {
    const gate = deferred();
    t.after(() => gate.resolve());
    const base = await fixture(t, async (_, res) => {
      res.writeHead(200, { 'content-type': 'text/event-stream' });
      res.write(wire(packet({ content: 'started' })));
      await gate.promise;
      res.end(wire(packet({}, 'stop')) + tail);
    });
    const result = await within(post(base, path + ':streamGenerateContent'));
    const reader = result.body.getReader();
    const first = await within(reader.read());
    assert.ok(new TextDecoder().decode(first.value).includes('started'));
    gate.resolve();
    let extra = '';
    await assert.rejects(async () => {
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        extra += new TextDecoder().decode(value);
      }
    });
    assert.ok(!extra.includes('STOP') && !extra.includes('private details'));
  }
});

test('downstream cancellation closes the active upstream request', async (t) => {
  const closed = deferred();
  const base = await fixture(t, (_, res) => {
    res.on('close', () => closed.resolve());
    res.writeHead(200, { 'content-type': 'text/event-stream' });
    res.write(wire(packet({ content: 'increment' })));
  });
  const ac = new AbortController();
  const result = await within(
    post(base, path + ':streamGenerateContent', textDoc, { signal: ac.signal }),
  );
  const reader = result.body.getReader();
  await within(reader.read());
  ac.abort();
  await within(closed.promise);
});

test('bridge waits for a backpressured downstream writer to drain before sending the next event', async (t) => {
  const blocked = deferred();
  let writes = 0;
  const base = await fixture(
    t,
    (_, res) => {
      res.writeHead(200, { 'content-type': 'text/event-stream' });
      res.end(
        wire(packet({ content: 'first' })) +
          wire(packet({ content: 'second' })) +
          wire(packet({}, 'stop')) +
          'data: [DONE]\n\n',
      );
    },
    (server) =>
      server.prependListener('request', (_, res) => {
        const write = res.write.bind(res);
        res.write = (...args) => {
          writes++;
          const accepted = write(...args);
          if (writes !== 1) return accepted;
          blocked.resolve(() => res.emit('drain'));
          return false;
        };
      }),
  );
  const resultPromise = post(base, path + ':streamGenerateContent');
  const unblock = await within(blocked.promise);
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(writes, 1);
  unblock();
  const output = await (await resultPromise).text();
  assert.equal(writes, 3);
  assert.match(output, /STOP/);
  assert.ok(!output.includes('usageMetadata'));
});

test('redirection is never followed; gateway failure details and incomplete unstreamed responses stay private', async (t) => {
  let otherCalled = 0,
    mode = 302;
  const other = await upstream(t, (_, res) => {
    otherCalled++;
    replyJSON(res, {});
  });
  const base = await fixture(t, (_, res) => {
    if (mode === 302) {
      res.writeHead(302, { location: other + '/capture' });
      res.end('private details');
    } else if (mode === 200)
      replyJSON(res, {
        model,
        choices: [{ index: 0, message: { content: 'private details' }, finish_reason: null }],
      });
    else replyJSON(res, { error: { message: 'private details' } }, mode);
  });
  for (const [status, want] of [
    [302, 502],
    [401, 401],
    [403, 403],
    [404, 404],
    [429, 429],
    [500, 502],
    [200, 502],
  ]) {
    mode = status;
    const result = await post(base, path + ':generateContent');
    assert.equal(result.status, want);
    const error = await result.json();
    assert.equal(error.error.code, want);
    assert.ok(!JSON.stringify(error).includes('private details'));
  }
  assert.equal(otherCalled, 0);
});
