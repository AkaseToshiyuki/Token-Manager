import test from 'node:test';
import assert from 'node:assert/strict';
import {createServer} from 'node:http';
import {discoverWindow,localCodexConfig} from './codex_local.mjs';

test('only the granted logical model and verified capacity reach client configuration', async t=>{
  let response={data:[{id:'selected',context_length:8192},{id:'other',context_length:65536}]},redirect=false,seen=0;
  const srv=createServer((req,res)=>{
    seen++;assert.equal(req.url,'/v1/models');assert.equal(req.headers.authorization,'Bearer fixture');
    if(redirect){res.writeHead(302,{location:'/untrusted'});res.end();return;}
    res.end(JSON.stringify(response));
  });
  await new Promise(r=>srv.listen(0,'127.0.0.1',r));t.after(()=>new Promise(r=>srv.close(r)));
  const base='http://127.0.0.1:'+srv.address().port+'/v1';
  const n=await discoverWindow(base,'selected','fixture');
  assert.equal(n,8192);const options=localCodexConfig(base,'selected',n);
  assert.ok(options.includes('model_context_window=8192'));assert.ok(options.includes('model_auto_compact_token_limit=6553'));assert.ok(!options.join(' ').includes('fixture'));
  for(const rows of [[],[{id:'selected'}],[{id:'selected',context_length:0}],[{id:'selected',context_length:'8192'}],[{id:'selected',context_length:1},{id:'selected',context_length:2}]]){
    response={data:rows};await assert.rejects(discoverWindow(base,'selected','fixture'));
  }
  const before=seen;redirect=true;await assert.rejects(discoverWindow(base,'selected','fixture'));assert.equal(seen,before+1);
  for(const unsafe of ['http://example.invalid/v1','http://name:pass@127.0.0.1/v1',base+'?key=bad',base+'/chat/completions']) await assert.rejects(discoverWindow(unsafe,'selected','fixture'));
  assert.equal(seen,before+1);
});

import {codexProfile} from './codex_profile.mjs';
test('standalone Codex profile binds Responses to granted metadata and keeps credentials external',()=>{
  const base='https://example.org/v1';
  for (const vision of [false,true]){
    const {config,catalog}=codexProfile(base,{id:'logical',context_length:8192,supports_vision:vision},'/local/models.json');
    const [m]=JSON.parse(catalog).models;
    assert.equal(m.context_window,8192);
    assert.deepEqual(m.input_modalities, vision?['text','image']:['text']);
    assert.match(config,/model_auto_compact_token_limit = 6553/);
    assert.match(config,/wire_api = "responses"/);
    assert.match(config,/env_key = "TOKENMANAGER_API_KEY"/);
  }
  assert.throws(()=>codexProfile('https://user@example.org/v1',{id:'m',context_length:1},'x'));
});
