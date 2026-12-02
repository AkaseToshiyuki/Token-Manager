// Drive the real Codex app-server through stdio. A synthetic host supplies a
// constant result to the only permitted dynamic function: no command is executed.
import assert from 'node:assert/strict';
import {spawn} from 'node:child_process';
import {createInterface} from 'node:readline';
import {discoverWindow,localCodexConfig} from './codex_local.mjs';
const [exe, base, work] = process.argv.slice(2);
assert.equal(new URL(base).hostname, '127.0.0.1');
const window=await discoverWindow(base+'/v1','logical/chat',process.env.TM_FIXTURE_KEY);
assert.equal(window,8192);
const cli = spawn(exe, ['--no-daemon', 'app-server', '--listen', 'stdio://',
  ...localCodexConfig(base+'/v1','logical/chat',window,'TM_FIXTURE_KEY'),'-c','analytics.enabled=false','-c','feedback.enabled=false'],
  {cwd:work, stdio:['pipe','pipe','pipe']});
cli.stderr.resume();
let seq=0, callbacks=new Map(), toolCalls=0, sawText=false, contextWindow, interrupting=false;
let done,fail;
const finished=new Promise((res,rej)=>{done=res;fail=rej});
const send = obj => cli.stdin.write(JSON.stringify(obj)+'\n');
const request = (method,params) => new Promise((res,rej)=>{
  const id=++seq;callbacks.set(id,[res,rej]);send({method,params,id});
});
const lines=createInterface({input:cli.stdout});
lines.on('line',line=>{
  try {
    const m=JSON.parse(line);
    if (!m.method && callbacks.has(m.id)) {
      const [res,rej]=callbacks.get(m.id);callbacks.delete(m.id);m.error?rej(Error(m.error.message)):res(m.result);
    } else if (m.method==='item/tool/call') {
      assert.equal(m.params.tool,'fixture_lookup');assert.deepEqual(m.params.arguments,{n:3});
      assert.equal(m.params.callId,'call_fixture');toolCalls++;
      send({id:m.id,result:{success:true,contentItems:[{type:'inputText',text:'synthetic-value-six'}]}});
    } else if (m.id!==undefined && m.method) {
      throw Error('unexpected Codex host request: '+m.method);
    } else if (m.method==='item/agentMessage/delta' && m.params.delta.includes('synthetic-done')) {
      sawText=true;
    } else if (m.method==='item/agentMessage/delta' && m.params.delta.includes('cancel-ready')) {
      request('turn/interrupt',{threadId:m.params.threadId,turnId:m.params.turnId}).catch(fail);
    } else if (m.method==='thread/tokenUsage/updated') {
      contextWindow=m.params.tokenUsage.modelContextWindow;
    } else if (m.method==='turn/completed') {
      if (interrupting) {assert.equal(m.params.turn.status,'interrupted');done();return;}
      assert.equal(m.params.turn.status,'completed');assert.equal(toolCalls,1);assert.ok(sawText);
      // Codex may expose a conservative usable window below the physical limit.
      assert.ok(contextWindow>7000 && contextWindow<=window, 'unexpected effective window: '+contextWindow);
      console.log('authorized directory window='+window+', Codex effective window='+contextWindow);
      interrupting=true;
      request('turn/start',{threadId:m.params.threadId,input:[{type:'text',text:'Start the synthetic cancellation fixture.'}]}).catch(fail);
    }
  } catch(e) {fail(e);}
});
const timer=setTimeout(()=>fail(Error('Codex host fixture timed out')),15000);
cli.on('exit',()=>fail(Error('Codex host fixture terminated before completing the turn')));
try {
  const interaction=async()=>{
    await request('initialize',{clientInfo:{name:'tm-smoke',version:'1'},capabilities:{experimentalApi:true}});
    send({method:'initialized'});
    const t=await request('thread/start',{cwd:work,model:'logical/chat',modelProvider:'tokenmanager',sandbox:'read-only',
      approvalPolicy:'never',ephemeral:true,dynamicTools:[{type:'function',name:'fixture_lookup',description:'Returns synthetic data',
        inputSchema:{type:'object',properties:{n:{type:'integer'}},required:['n'],additionalProperties:false},deferLoading:false}]});
    await request('turn/start',{threadId:t.thread.id,input:[{type:'text',text:'Use only the synthetic fixture.'}]});
    await finished;
  };
  await Promise.race([interaction(),finished]);
} finally {clearTimeout(timer);lines.close();cli.stdin.end();cli.kill();}
