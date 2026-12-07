import assert from 'node:assert/strict';
import { mkdtemp, readFile, rm, stat } from 'node:fs/promises';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { writeOpenCodeGLMProfile } from './opencode_glm_profile.mjs';

test('OpenCode discovers the granted route and writes an exclusive credential-free configuration', async t => {
  const key = 'test-key-not-for-persistence';
  const modelID = 'local/glm';
  let row;
  const directory = createServer((req, res) => {
    assert.equal(req.url, '/v1/models');
    assert.equal(req.headers.authorization, 'Bearer ' + key);
    res.end(JSON.stringify({ data: [row] }));
  });
  await new Promise(resolve => directory.listen(0, '127.0.0.1', resolve));
  t.after(() => new Promise(resolve => directory.close(resolve)));
  const base = 'http://127.0.0.1:' + directory.address().port + '/v1';
  const dir = await mkdtemp(join(tmpdir(), 'opencode-profile-'));
  t.after(() => rm(dir, { recursive: true, force: true }));

  for (const [window, vision, output] of [[200000, true, 32768], [8193, false, 4096]]) {
    row = { id: modelID, context_length: window, supports_vision: vision, supports_video: true };
    const path = join(dir, String(window));
    await writeOpenCodeGLMProfile(path, base + '/', modelID, key);
    const contents = await readFile(path, 'utf8');
    assert.ok(!contents.includes(key));
    const { model, small_model, provider } = JSON.parse(contents);
    assert.equal(model, 'tokenmanager/' + modelID);
    assert.equal(small_model, model);
    assert.equal(provider.tokenmanager.npm, '@ai-sdk/openai-compatible');
    assert.deepEqual(provider.tokenmanager.options, { baseURL: base, apiKey: '{env:TOKENMANAGER_API_KEY}', includeUsage: true });
    const entry = provider.tokenmanager.models[modelID];
    assert.deepEqual(entry.limit, { context: window, output });
    assert.equal(entry.attachment, vision);
    assert.deepEqual(entry.modalities, { input: vision ? ['text', 'image'] : ['text'], output: ['text'] });
    assert.equal(entry.interleaved.field, 'reasoning_content');
    assert.equal(entry.options.reasoningEffort, 'high');
    for (const [variant, effort] of Object.entries({ off: 'none', low: 'low', medium: 'medium', high: 'high', max: 'max' })) {
      assert.equal(entry.variants[variant].reasoningEffort, effort);
    }
    if (process.platform !== 'win32') assert.equal((await stat(path)).mode & 0o777, 0o600);
    await assert.rejects(writeOpenCodeGLMProfile(path, base, modelID, key), { code: 'EEXIST' });
    assert.equal(await readFile(path, 'utf8'), contents);
  }
  const missing = join(dir, 'missing');
  await assert.rejects(writeOpenCodeGLMProfile(missing, base, 'ungranted', key), /No verified runtime window/);
  await assert.rejects(stat(missing), { code: 'ENOENT' });
});
