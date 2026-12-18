// Read-only companion for clients that discard SSE comments.
import { pathToFileURL } from 'node:url';
import { setTimeout as sleep } from 'node:timers/promises';

export async function readQueue(base, key, protocol = 'openai') {
  const url = new URL(base);
  const local = ['127.0.0.1', '[::1]'].includes(url.hostname);
  if (
    (url.protocol !== 'https:' && !(local && url.protocol === 'http:')) ||
    url.username ||
    url.password ||
    url.search ||
    url.hash ||
    !/^\/v1\/?$/.test(url.pathname) ||
    !key ||
    !['openai', 'claude'].includes(protocol)
  ) {
    throw Error('配置无效');
  }
  url.pathname = '/v1/queue';
  const headers =
    protocol === 'claude'
      ? { 'x-api-key': key, 'anthropic-version': '2023-06-01' }
      : { Authorization: 'Bearer ' + key };
  const res = await fetch(url, {
    headers,
    redirect: 'error',
    signal: AbortSignal.timeout(5000),
  });
  if (!res.ok) {
    await res.body?.cancel();
    throw Error('HTTP ' + res.status);
  }
  const { items } = await res.json();
  if (!Array.isArray(items)) throw Error('无效队列');
  return items.map((item) => {
    if (
      !Number.isSafeInteger(item.position) ||
      item.position < 1 ||
      !/^[A-Za-z0-9_]{8,64}$/.test(item.ticket) ||
      !['key_concurrency', 'backend_capacity'].includes(item.reason)
    )
      throw Error('无效位次');
    const eta = Number.isSafeInteger(item.estimated_start_at)
      ? new Date(item.estimated_start_at).toLocaleTimeString('zh-CN', {
          hour12: false,
        })
      : '—';
    const reason =
      item.reason === 'key_concurrency' ? 'Key 并发已满' : '后端槽位已满';
    return (
      item.ticket.slice(0, 8) +
      ' · ' +
      reason +
      ' · 第 ' +
      item.position +
      ' 位 · 预计开始 ' +
      eta
    );
  });
}

async function watch() {
  const {
    TOKENMANAGER_BASE_URL: base,
    TOKENMANAGER_API_KEY: key,
    TOKENMANAGER_PROTOCOL: protocol,
  } = process.env;
  let last;
  do {
    const rows = await readQueue(base, key, protocol);
    const text = rows.join('\n') || '无等待请求';
    if (text !== last) console.log(text);
    last = text;
    if (process.argv.includes('--once')) break;
    await sleep(2000);
  } while (true);
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href)
  watch().catch(() => {
    console.error('无法读取队列，请检查 HTTPS 或本机回环地址和密钥权限。');
    process.exitCode = 1;
  });
