// Return only the requested entry from TokenManager's authenticated model directory.
export async function discoverModel(base, model, key) {
  const url = new URL(base);
  const loopback = ['127.0.0.1', '[::1]'].includes(url.hostname);
  if (url.protocol !== 'https:' && !(loopback && url.protocol === 'http:')) {
    throw Error('Use TLS or literal HTTP loopback.');
  }
  if (url.username || url.password || url.search || url.hash || !/^\/v1\/?$/.test(url.pathname)) {
    throw Error('Expected an OpenAI listener URL ending in /v1, without credentials, query or fragment.');
  }
  if (!model || model.length > 128 || !key || key.length > 4096 || /[\r\n]/.test(key)) {
    throw Error('Set TOKENMANAGER_MODEL and TOKENMANAGER_API_KEY.');
  }
  url.pathname = '/v1/models';
  const response = await fetch(url, {
    headers: { authorization: 'Bearer ' + key },
    redirect: 'error',
    signal: AbortSignal.timeout(5000),
  });
  if (!response.ok || !response.body) {
    await response.body?.cancel().catch(() => {});
    throw Error('Model discovery failed; check the listener, TLS and key grant.');
  }
  const chunks = [];
  let bytes = 0;
  for await (const chunk of response.body) {
    bytes += chunk.byteLength;
    if (bytes > 4 * 1024 * 1024) throw Error('Model directory exceeds limit.');
    chunks.push(chunk);
  }
  let directory;
  try {
    directory = JSON.parse(Buffer.concat(chunks).toString('utf8'));
  } catch {
    throw Error('Malformed model directory.');
  }
  const entries = Array.isArray(directory?.data) ? directory.data.filter(row => row?.id === model) : [];
  const window = entries[0]?.context_length;
  if (entries.length !== 1 || !Number.isSafeInteger(window) || window < 1 || window > 2147483647) {
    throw Error('No verified runtime window for the selected authorized logical model; refresh backend discovery.');
  }
  return entries[0];
}
