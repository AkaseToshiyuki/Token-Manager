// Use the installed DSH plugin's public registration seam. No DSH profile,
// persisted settings, real API keys, or model generation are needed.
import assert from 'node:assert/strict';
import {readFile} from 'node:fs/promises';
import {join} from 'node:path';
import {pathToFileURL} from 'node:url';

const [modules, base] = process.argv.slice(2);
assert.equal(new URL(base).hostname, '127.0.0.1');
const {apply} = await import(pathToFileURL(join(modules, '@deepseek-ai/dsh-llm-pi-ai/lib/index.js')));
const route = 'tm-fixture';
let directory = {};
// DSH 0.1 takes a plain provider map; 0.2 reads the same map through get().
const configuration = () => ({providers:Object.defineProperty({...directory}, 'get', {value:() => directory})});
let discover, adapter;
const ctx = {
  fiber: {}, get() {}, on() {}, inject() {},
  llm: {
    registerConfigurableProviders() { return {replace() {}}; },
    registerModelDiscovery(_ns, callback) { discover = callback; },
    registerAdapter(_routes, installed) { adapter = installed; return {replace() {}}; },
  },
};
apply(ctx, configuration());
const found = await discover({provider:route, baseURL:base+'/v1', api:'openai-completions', apiKey:'fixture'});
assert.deepEqual(found, [
  {id:'logical/known', name:'logical/known', contextWindow:8192},
  {id:'logical/unknown', name:'logical/unknown'},
]);

// Adopt the candidate on an in-memory custom route; resolveModel is the
// interface the DSH compactor consults before it calculates pressure.
directory = {[route]: {baseURL:base+'/v1', api:'openai-completions', models:[found[0]]}};
apply(ctx, configuration());
const info = await adapter.resolveModel(route, 'logical/known');
assert.equal(info.context.contextWindow, 8192);

// Exercise the real pressure decision with synthetic token counts. A pruner
// drops the measured pressure so this never calls a model or writes a session.
const {BasicCompactionEngine} = await import(pathToFileURL(join(modules, '@deepseek-ai/dsh-compaction-basic/lib/index.js')));
let tokens = 6143, prunes = 0;
const metered = {
  reflect: {provide() {}},
  llm: {resolveModelInfo: (...args) => adapter.resolveModel(...args)},
  tokenMeter: {measure: () => ({totalTokens:tokens})},
  get: name => name === 'toolResultPruner' ? {pruneSession() { prunes++; tokens = 0; }} : undefined,
};
const agent = {session:{seq:0, requestHeader:() => ({config:{provider:route, model:'logical/known', maxTokens:1024}})}};
const manifest = JSON.parse(await readFile(join(modules,'@deepseek-ai/dsh-compaction-basic/package.json'),'utf8'));
const policy = manifest.version.startsWith('0.1.') ? {thresholdRatio:0.75} : {headroomTokens:1024, thresholdRatio:0.8};
const compactor = new BasicCompactionEngine(metered, {auto:false, ...policy});
await compactor.compactIfNeeded(agent, 'pressure');
assert.equal(prunes, 0);
tokens = 6144;
await compactor.compactIfNeeded(agent, 'pressure');
assert.equal(prunes, 1); // min(floor(8192 * 0.8), 8192 - 1024 - 1024).
