// No DSH profile, credentials or external network; only a loopback fixture.
import assert from 'node:assert/strict';
import {pathToFileURL} from 'node:url';
import {join} from 'node:path';
const [modules,base,field]=process.argv.slice(2);
assert.equal(new URL(base).hostname,'127.0.0.1');
const pi=join(modules,'@earendil-works/pi-ai/dist');
const {stream}=await import(pathToFileURL(join(pi,'api/openai-completions.js')));
const {normalizeContext}=await import(pathToFileURL(join(pi,'utils/transcript.js')));
const model={id:'logical/chat',name:'fixture',api:'openai-completions',provider:'fixture',
  baseUrl:base+'/v1',input:['text'],reasoning:true,contextWindow:8192,maxTokens:256,
  cost:{input:0,output:0,cacheRead:0,cacheWrite:0}};
const messages=[];
for(const [index,text] of ['fixture','合成追问','another synthetic follow-up'].entries()){
  messages.push({role:'user',content:[{type:'text',text}],timestamp:index+1});
  let sent=false;
  const events=stream(model,normalizeContext({messages}),{apiKey:'fixture',maxRetries:0,
    onPayload(body){
      const previous=body.messages.filter(m=>m.role==='assistant');
      assert.equal(previous.length,index);
      for(const m of previous) if(field!=='none') assert.ok(Object.hasOwn(m,field));
      sent=true;
    }});
  for await(const _event of events){}
  const reply=await events.result();
  assert.ok(sent);assert.equal(reply.stopReason,'stop',reply.errorMessage);
  assert.equal(reply.content.find(c=>c.type==='text')?.text,'mock answer');
  messages.push(reply);
}
