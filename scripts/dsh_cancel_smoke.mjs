// Actual DSH plugin and pi-ai transport; only the in-memory credentials and
// loopback server are fixtures. No user profile or model is involved.
import assert from 'node:assert/strict';
import {join} from 'node:path';
import {pathToFileURL} from 'node:url';
const [modules, base] = process.argv.slice(2);
assert.equal(new URL(base).hostname, '127.0.0.1');
const {apply} = await import(pathToFileURL(join(modules, '@deepseek-ai/dsh-llm-pi-ai/lib/index.js')));

let adapter;
const ctx = {
  fiber: {}, on() {}, inject() {},
  get(name) {
    if (name === 'credentials') return {resolve: async () => ({value: 'fixture'})};
  },
  llm: {
    registerConfigurableProviders() { return {replace() {}}; },
    registerModelDiscovery() {},
    registerAdapter(_routes, installed) { adapter = installed; return {replace() {}}; },
  },
};
const provider = 'tm-fixture', model = 'logical/chat';
const directory = {[provider]: {
  baseURL: base + '/v1', api: 'openai-completions', apiKeyEnv: 'TM_FIXTURE_KEY',
  models: [{id: model, contextWindow: 8192}],
}};
apply(ctx, {providers:Object.defineProperty({...directory},'get',{value:()=>directory})});

const controller = new AbortController();
let partial = '', terminal;
try {
  for await (const event of adapter.stream({
    provider, model, signal: controller.signal,
    messages: [{role: 'user', content: [{type: 'text', text: 'fixture'}]}],
  })) {
    if (event.type === 'text-delta') {
      partial += event.text;
      if (partial === 'partial-fixture') controller.abort();
    }
    if (event.type === 'finish') terminal = event.reason.kind;
  }
} catch (error) {
  assert.equal(error.code, 'ABORTED');
  terminal = 'aborted';
}
assert.equal(partial, 'partial-fixture');
assert.equal(terminal, 'aborted');
// Do not exit (which would itself close sockets) until the still-running test
// upstream has observed request cancellation and the gateway has finalized.
const ack = await fetch(base + '/fixture/observed', {signal: AbortSignal.timeout(4000)});
assert.equal(ack.status, 204);
