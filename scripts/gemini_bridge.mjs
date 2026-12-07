// Client-side, credential-stateless adapter; it never logs traffic or runs tools.
import http from 'node:http';
import { once } from 'node:events';
import { pathToFileURL } from 'node:url';
import { strictJSON, toChat, Stream } from './gemini_wire.mjs';

const MiB = 1024 * 1024;
const errorNames = {
  400: 'INVALID_ARGUMENT',
  401: 'UNAUTHENTICATED',
  403: 'PERMISSION_DENIED',
  404: 'NOT_FOUND',
  405: 'INVALID_ARGUMENT',
  408: 'DEADLINE_EXCEEDED',
  409: 'ABORTED',
  413: 'RESOURCE_EXHAUSTED',
  415: 'INVALID_ARGUMENT',
  429: 'RESOURCE_EXHAUSTED',
  501: 'UNIMPLEMENTED',
  502: 'UNAVAILABLE',
  503: 'UNAVAILABLE',
  504: 'DEADLINE_EXCEEDED',
};
class Failure extends Error {
  constructor(code) {
    super(errorNames[code]);
    this.code = code;
  }
}
function reject(code) {
  throw new Failure(code);
}
function json(res, status, value) {
  res.writeHead(status, { 'content-type': 'application/json; charset=utf-8' });
  res.end(JSON.stringify(value));
}
function endpoint(value) {
  if (
    typeof value !== 'string' ||
    value !== value.trim() ||
    !/^https?:\/\/[^@/?#\\\s]+(?:\/v1\/?|\/)?$/.test(value)
  )
    throw Error('Invalid upstream');
  const u = new URL(value);
  if (u.protocol === 'http:') {
    if (!/^(?:127\.(?:\d+\.){2}\d+|localhost|\[::1\])$/.test(u.hostname))
      throw Error('HTTP requires loopback');
    if (u.hostname === 'localhost') u.hostname = '127.0.0.1';
  }
  return u.origin + '/v1';
}
function modelOK(id) {
  return (
    typeof id === 'string' && /^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$/.test(id) && !id.includes('..')
  );
}
function single(req, name) {
  const values = req.headersDistinct[name];
  return values?.length === 1 ? values[0] : undefined;
}
function route(req) {
  // Do not URL-normalize potentially ambiguous path segments before validation.
  const raw = req.url;
  if (!raw.startsWith('/') || raw.includes('#') || raw.includes('\\') || raw.length > 2048)
    reject(400);
  const at = raw.indexOf('?');
  const path = at < 0 ? raw : raw.slice(0, at);
  const params = new URLSearchParams(at < 0 ? '' : raw.slice(at + 1));
  const match = /^\/v1beta\/models(?:\/(.+))?$/.exec(path);
  if (!match) reject(404);
  let id, action;
  if (match[1]) {
    try {
      id = decodeURIComponent(match[1]);
    } catch {
      reject(400);
    }
    if (req.method === 'POST') {
      const suffix = /:(streamGenerateContent|generateContent|countTokens)$/.exec(id);
      if (!suffix) reject(404);
      action = suffix[1];
      id = id.slice(0, -suffix[0].length);
    }
    if (!modelOK(id)) reject(400);
  }
  if (req.method !== 'GET' && !(req.method === 'POST' && action)) reject(405);
  let start = 0,
    size;
  for (const [k, v] of params) {
    if (params.getAll(k).length !== 1) reject(400);
    if (action === 'streamGenerateContent' && k === 'alt' && v === 'sse') continue;
    if (!id && k === 'pageSize' && /^[1-9][0-9]{0,3}$/.test(v) && +v <= 1000) {
      size = +v;
      continue;
    }
    if (!id && k === 'pageToken' && /^offset-[0-9]{1,5}$/.test(v)) {
      start = +v.slice(7);
      continue;
    }
    reject(400); // Never accept keys in URLs or route upstream based on query fields.
  }
  return { id, action, start, size };
}
const media = (h) => (h || '').split(';', 1)[0].trim().toLowerCase();
// One growing buffer avoids per-chunk object retention on byte-at-a-time input.
function boundedBytes(limit, errorCode) {
  let data = Buffer.alloc(0),
    used = 0;
  return {
    append(b) {
      const next = used + b.byteLength;
      if (next > limit) reject(errorCode);
      if (next > data.length) {
        const grow = Buffer.allocUnsafe(Math.min(limit, Math.max(1024, next, data.length * 2)));
        data.copy(grow, 0, 0, used);
        data = grow;
      }
      data.set(b, used);
      used = next;
    },
    take() {
      const slice = data.subarray(0, used);
      used = 0;
      return slice;
    },
  };
}
async function bodyJson(body, limit, failure, measure) {
  const bytes = boundedBytes(limit, failure === 400 ? 413 : failure);
  if (!body) reject(failure);
  for await (const chunk of body) bytes.append(chunk);
  const payload = bytes.take();
  if (measure) measure.size = payload.byteLength;
  try {
    return strictJSON(new TextDecoder('utf-8', { fatal: true }).decode(payload), limit);
  } catch {
    reject(measure && measure.size > MiB ? 413 : failure);
  }
}
function authorizedModels(result) {
  if (!Array.isArray(result?.data) || result.data.length > 8192) reject(502);
  const seen = new Set();
  return result.data.map((m) => {
    if (!modelOK(m?.id) || seen.has(m.id)) reject(502);
    seen.add(m.id);
    const record = {
      name: 'models/' + m.id,
      displayName: m.id,
      baseModelId: m.id,
      supportedGenerationMethods: ['generateContent', 'streamGenerateContent'],
    };
    if (m.context_length !== undefined) {
      if (
        !Number.isSafeInteger(m.context_length) ||
        m.context_length <= 0 ||
        m.context_length > 2147483647
      )
        reject(502);
      record.inputTokenLimit = m.context_length;
    }
    return record;
  });
}

// Split bytes before UTF-8 decoding: arbitrary transport/chunk boundaries, including CR|LF.
async function* lines(stream) {
  const line = boundedBytes(MiB, 502);
  let total = 0,
    skipLF = false;
  const decoder = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true });
  for await (const block of stream) {
    total += block.byteLength;
    if (total > 16 * MiB) reject(502);
    let from = 0;
    for (let i = 0; i < block.length; i++) {
      const b = block[i];
      if (skipLF) {
        skipLF = false;
        if (b === 10) {
          from = i + 1;
          continue;
        }
      }
      if (b !== 10 && b !== 13) continue;
      line.append(block.subarray(from, i));
      const value = decoder.decode(line.take());
      from = i + 1;
      skipLF = b === 13;
      yield value;
    }
    line.append(block.subarray(from));
  }
}
async function* events(body) {
  let data = [],
    bytes = 0,
    n = 0,
    first = true;
  if (!body) reject(502);
  for await (let line of lines(body)) {
    if (first) {
      first = false;
      line = line.replace(/^\uFEFF/, '');
    }
    if (!line) {
      if (data.length) yield data.join('\n');
      data = [];
      bytes = 0;
      n = 0;
      continue;
    }
    bytes += Buffer.byteLength(line) + 1;
    if (bytes > MiB || ++n > 4096) reject(502);
    const colon = line.indexOf(':');
    const field = colon < 0 ? line : line.slice(0, colon);
    const value = colon < 0 ? '' : line.slice(colon + 1).replace(/^ /, '');
    if (field === 'data') data.push(value);
    if (field === 'event' && value === 'error') reject(502);
  }
}
async function sendEvent(res, event, signal) {
  if (!res.headersSent)
    res.writeHead(200, {
      'content-type': 'text/event-stream; charset=utf-8',
      'x-accel-buffering': 'no',
    });
  if (!res.write('data: ' + JSON.stringify(event) + '\n\n')) await once(res, 'drain', { signal });
}
async function relay(req, res, base) {
  const expected = String(req.socket.localPort);
  const host = single(req, 'host');
  if (
    req.socket.localAddress !== '127.0.0.1' ||
    !['127.0.0.1:' + expected, 'localhost:' + expected].includes(host) ||
    req.headersDistinct.origin ||
    req.headers['sec-fetch-site'] === 'cross-site'
  )
    reject(403);
  const { id, action, size, start } = route(req);
  const key = single(req, 'x-goog-api-key');
  if (!key || !/^[A-Za-z0-9._~-]{1,512}$/.test(key)) reject(401);
  if (action === 'countTokens') reject(501);
  if (
    !action &&
    (req.headers['transfer-encoding'] || Number(req.headers['content-length'] || 0) !== 0)
  )
    reject(400);
  const ac = new AbortController();
  const signal = AbortSignal.any([ac.signal, AbortSignal.timeout(600000)]);
  const closed = () => ac.abort();
  res.on('close', closed);
  const headers = {
    authorization: 'Bearer ' + key,
    accept: action === 'streamGenerateContent' ? 'text/event-stream' : 'application/json',
  };
  try {
    const stream = action === 'streamGenerateContent';
    let body,
      thoughts = false;
    if (action) {
      if (
        media(single(req, 'content-type')) !== 'application/json' ||
        req.headers['content-encoding']
      )
        reject(415);
      if (Number(req.headers['content-length']) > 16 * MiB) reject(413);
      const measure = {};
      const doc = await bodyJson(req.iterator({ destroyOnReturn: false }), 16 * MiB, 400, measure);
      try {
        body = JSON.stringify(toChat(doc, id, stream));
        thoughts = doc.generationConfig?.thinkingConfig?.includeThoughts === true;
      } catch {
        reject(400);
      }
      let mediaBytes = 0;
      for (const msg of doc.contents) {
        for (const p of msg.parts) mediaBytes += p.inlineData?.data.length ?? 0;
      }
      if (measure.size - mediaBytes > MiB || Buffer.byteLength(body) - mediaBytes > MiB || Buffer.byteLength(body) > 16 * MiB) reject(413);
      headers['content-type'] = 'application/json';
    }
    const reply = await fetch(base + (action ? '/chat/completions' : '/models'), {
      method: action ? 'POST' : 'GET',
      headers,
      body,
      signal,
      redirect: 'manual',
    });
    if (!reply.ok) {
      reject(
        [400, 401, 403, 404, 408, 409, 413, 415, 429, 503, 504].includes(reply.status)
          ? reply.status
          : 502,
      );
    }
    const type = media(reply.headers.get('content-type'));
    if (type !== (stream ? 'text/event-stream' : 'application/json')) reject(502);
    if (!action) {
      const models = authorizedModels(await bodyJson(reply.body, 2 * MiB, 502));
      if (id) {
        const model = models.find((m) => m.baseModelId === id);
        if (!model) reject(404);
        return json(res, 200, model);
      }
      const end = size === undefined ? models.length : start + size;
      return json(res, 200, {
        models: models.slice(start, end),
        ...(end < models.length ? { nextPageToken: 'offset-' + end } : {}),
      });
    }
    const state = new Stream(id, thoughts);
    const convert = (packet) => {
      if (packet?.model !== undefined && packet.model !== id) reject(502);
      return state.event(packet);
    };
    if (!stream) {
      const doc = await bodyJson(reply.body, 4 * MiB, 502);
      const answer = convert(doc);
      if (!answer || !state.finished) reject(502);
      if (state.usage) answer.usageMetadata = state.usage;
      return json(res, 200, answer);
    }
    let terminal,
      packets = 0;
    for await (const record of events(reply.body)) {
      if (record === '[DONE]') {
        if (!terminal || !state.finished) reject(502);
        if (state.usage) terminal.usageMetadata = state.usage;
        await sendEvent(res, terminal, signal);
        return res.end();
      }
      if (++packets > 65536) reject(502);
      const next = convert(strictJSON(record, MiB));
      if (!next) continue;
      if (state.finished)
        terminal = next; // Hold tools/finish until the upstream commits with [DONE].
      else await sendEvent(res, next, signal);
    }
    reject(502); // A partial upstream stream is never a successful Gemini finish.
  } catch (error) {
    if (signal.aborted && !ac.signal.aborted) reject(504);
    throw error;
  } finally {
    res.off('close', closed);
    ac.abort(); // also releases unread error/redirect bodies without following Location.
  }
}
export function createGeminiBridge({ upstream }) {
  const base = endpoint(upstream);
  const server = http.createServer(
    { maxHeaderSize: 16384, headersTimeout: 15000, requestTimeout: 30000 },
    (req, res) => {
      res.setHeader('cache-control', 'no-store');
      res.setHeader('x-content-type-options', 'nosniff');
      void relay(req, res, base).catch((error) => {
        if (res.destroyed) return;
        if (res.headersSent) return res.destroy();
        const code = error instanceof Failure ? error.code : 502;
        res.setHeader('connection', 'close');
        json(res, code, {
          error: {
            code,
            status: errorNames[code],
            message: code === 501 ? 'Exact token counting is not available.' : errorNames[code],
          },
        });
      });
    },
  );
  server.maxConnections = 64;
  return server;
}
export async function listenGeminiBridge(server, port) {
  if (!Number.isInteger(port) || port < 0 || port > 65535) throw Error('Invalid port');
  server.listen(port, '127.0.0.1');
  await once(server, 'listening');
  return server.address().port;
}
if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    let upstream, port;
    for (let i = 2; i < process.argv.length; i += 2) {
      const arg = process.argv[i],
        value = process.argv[i + 1];
      if (arg === '--upstream' && upstream === undefined && value) upstream = value;
      else if (arg === '--port' && port === undefined && /^[1-9][0-9]{0,4}$/.test(value))
        port = Number(value);
      else throw Error('Invalid arguments');
    }
    const server = createGeminiBridge({ upstream });
    await listenGeminiBridge(server, port ?? 8765);
  } catch {
    process.stderr.write(
      'Cannot start Gemini bridge. Use --upstream <gateway /v1 URL> [--port <1-65535>].\n',
    );
    process.exitCode = 1;
  }
}
