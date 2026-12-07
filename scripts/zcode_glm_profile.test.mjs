import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { mkdtemp, readFile, rm, stat } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { writeGLMProfile } from './zcode_glm_profile.mjs';

test('ZCode personal provider uses the granted window, image capability and GLM levels', async t => {
  let row = { id: 'glm', context_length: 358400, supports_vision: true };
  const server = createServer((req, res) => {
    assert.equal(req.url, '/v1/models');
    assert.equal(req.headers.authorization, 'Bearer fixture');
    res.end(JSON.stringify({ data: [row] }));
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  t.after(() => new Promise(resolve => server.close(resolve)));
  const dir = await mkdtemp(join(tmpdir(), 'zcode-profile-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const url = 'http://127.0.0.1:' + server.address().port + '/v1/';
  for (const [i, window, image, limit] of [[0, 358400, true, 32768], [1, 8192, false, 4096]]) {
    if (i) row = { id: 'glm', context_length: window, supports_video: true };
    const path = join(dir, String(i));
    await writeGLMProfile(path, url, 'glm', 'fixture');
    const original = await readFile(path, 'utf8');
    const { config } = JSON.parse(original);
    const rule = config.modelConfigRules.providerModelRules[0];
    assert.equal(rule.config.properties.contextWindow, window);
    assert.equal(rule.config.properties.inputFormat.supportsImage, image);
    assert.equal(rule.config.properties.inputFormat.supportsVideo, i === 1);
    assert.equal(rule.config.optionSpecs.maxOutputTokens.max, limit);
    assert.ok(rule.config.optionSpecs.reasoningLevel.values.includes(config.defaultModelSelection.options.reasoningLevel));
    const provider = config.providerConfigRules.providerRules[0];
    assert.equal(provider.config.api.baseUrl, url.slice(0,-1));
    assert.equal(provider.config.api.type, 'openai-chat-completions');
    assert.equal(provider.providerId, rule.providerId);
    assert.deepEqual(provider.config.personalModelIds, [rule.modelId]);
    if (process.platform !== 'win32') assert.equal((await stat(path)).mode & 0o777, 0o600);
    await assert.rejects(writeGLMProfile(path, url, 'glm', 'fixture'), { code: 'EEXIST' });
    assert.equal(await readFile(path, 'utf8'), original);
  }
  await assert.rejects(writeGLMProfile(join(dir,'wrong'), url, 'not-granted', 'fixture'));
});
