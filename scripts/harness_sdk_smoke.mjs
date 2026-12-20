// Invoked by TestInstalledHarnessSDKs with a loopback fixture and synthetic data.
import assert from 'node:assert/strict';
import {existsSync} from 'node:fs';
import {pathToFileURL} from 'node:url';
import {join} from 'node:path';

const [root, base, mode] = process.argv.slice(2);
assert.equal(new URL(base).hostname, '127.0.0.1');
const moduleAt = file => import(pathToFileURL(join(root, file)).href);
const pi = '@earendil-works/pi-ai/dist';
const {stream} = await moduleAt(pi + '/api/openai-completions.js');
const transcript = pi + '/utils/transcript.js';
const normalizeContext = existsSync(join(root, transcript)) ? (await moduleAt(transcript)).normalizeContext : value => value;
const model = {id:'logical/chat', name:'test', api:'openai-completions', provider:'fixture',
  baseUrl:base+'/v1', input:['text'], reasoning:false, contextWindow:4096, maxTokens:256,
  cost:{input:0,output:0,cacheRead:0,cacheWrite:0}};
const schema = {type:'object',properties:{n:{type:'integer'}},required:['n']};
const tools = [{name:'double',description:'Double an integer',parameters:schema}];
const messages = [{role:'user',content:[{type:'text',text:'fixture'}],timestamp:1}];
async function turn() {
  const feed=stream(model,normalizeContext({messages,tools}),{apiKey:'fixture',maxRetries:0});
  const events=[];
  for await(const event of feed) events.push(event.type);
  return [await feed.result(), events];
}
if(mode==='parallel') {
  const [first, events]=await turn();
  assert.equal(first.stopReason,'toolUse',first.errorMessage);
  const calls=first.content.filter(c=>c.type==='toolCall');
  assert.deepEqual(calls.map(c=>[c.id,c.name,c.arguments]),[['call_a','double',{n:12}],['call_b','double',{n:34}]]);
  assert.ok(events.filter(e=>e==='toolcall_delta').length>=4);
  assert.equal(first.usage.input,5);assert.equal(first.usage.cacheRead,2);assert.equal(first.usage.output,4);assert.equal(first.usage.totalTokens,11);
  messages.push(first,...calls.reverse().map(c=>({role:'toolResult',toolCallId:c.id,toolName:c.name,isError:false,content:[{type:'text',text:String(c.arguments.n*2)}],timestamp:2})));
  const [last]=await turn();assert.equal(last.stopReason,'stop',last.errorMessage);
  process.exit(0);
}
const [first, events] = await turn();
assert.equal(first.stopReason,'toolUse', first.errorMessage);
assert.equal(first.usage.input,7);
assert.equal(first.usage.output,2);
assert.equal(first.usage.totalTokens,9);
assert.ok(events.includes('toolcall_delta'));
const call=first.content.find(c=>c.type==='toolCall');
assert.equal(call.name,'double');assert.deepEqual(call.arguments,{n:3});
messages.push(first,{role:'toolResult',toolCallId:call.id,toolName:call.name,isError:false,
  content:[{type:'text',text:String(2*call.arguments.n)}],timestamp:2});
const [last] = await turn();
assert.equal(last.stopReason,'stop',last.errorMessage);
assert.equal(last.content.find(c=>c.type==='text').text,'six');

const {default:Anthropic}=await moduleAt('@anthropic-ai/sdk/index.mjs');
const client=new Anthropic({apiKey:'fixture',baseURL:base,maxRetries:0});
const catalog=await client.models.list({limit:1});
assert.equal(catalog.data.length,1);
const alias=catalog.data[0].id;
assert.equal(alias,'claude-compat@fixture');
assert.equal(catalog.data[0].display_name,model.id);
assert.equal(catalog.data[0].max_input_tokens,4096);
assert.deepEqual(await client.models.retrieve(alias),catalog.data[0]);
const history=[{role:'user',content:'fixture'}];
const options={model:alias,max_tokens:256,tools:[{name:'double',description:'Double',input_schema:schema}],messages:history};
const msg=await client.messages.stream(options).finalMessage();
assert.equal(msg.model,alias);
assert.equal(msg.stop_reason,'tool_use');
assert.deepEqual(msg.content.map(c=>[c.type,c.name,c.input]),[['tool_use','double',{n:3}]]);
const block=msg.content[0];
history.push({role:'assistant',content:msg.content},{role:'user',content:[{type:'tool_result',tool_use_id:block.id,content:String(2*block.input.n)}]});
const end=await client.messages.stream(options).finalMessage();
assert.equal(end.model,alias);
assert.equal(end.stop_reason,'end_turn');assert.equal(end.content[0].text,'six');
assert.equal(end.usage.input_tokens,7);assert.equal(end.usage.output_tokens,2);
