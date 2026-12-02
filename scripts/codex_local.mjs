// Only contacts the explicitly configured TokenManager; no config files are written.
import {spawn} from 'node:child_process';
import {pathToFileURL} from 'node:url';

export async function discoverWindow(base, model, key) {
  const url = new URL(base);
  const local = ['127.0.0.1','[::1]'].includes(url.hostname);
  if ((!local || url.protocol !== 'http:') && url.protocol !== 'https:') throw Error('Use TLS or literal HTTP loopback.');
  if (url.username || url.password || url.search || url.hash || !/^\/v1\/?$/.test(url.pathname))
    throw Error('Expected an OpenAI listener URL ending in /v1, without credentials, query or fragment.');
  if (!model || model.length > 128 || !key || key.length > 4096 || /[\r\n]/.test(key)) throw Error('Set TOKENMANAGER_MODEL and TOKENMANAGER_API_KEY.');
  url.pathname='/v1/models';
  const res=await fetch(url,{headers:{authorization:'Bearer '+key},redirect:'error',signal:AbortSignal.timeout(5000)});
  if (!res.ok || !res.body) {await res.body?.cancel().catch(()=>{});throw Error('Model discovery failed; check the listener, TLS and key grant.');}
  const reader=res.body.getReader();const chunks=[];let bytes=0;
  try { for (;;) {
    const {value,done}=await reader.read();if(done)break;
    bytes+=value.length;if(bytes>4*1024*1024)throw Error('Model directory exceeds limit.');
    chunks.push(value);
  }} finally {await reader.cancel().catch(()=>{});}
  let body;try{body=JSON.parse(Buffer.concat(chunks).toString('utf8'));}catch{throw Error('Malformed model directory.');}
  const rows=Array.isArray(body.data) ? body.data.filter(row=>row?.id===model) : [];
  const n=rows[0]?.context_length;
  if(rows.length!==1 || !Number.isSafeInteger(n) || n<1 || n>2147483647)
    throw Error('No verified runtime window for the selected authorized logical model; refresh backend discovery.');
  return n;
}

export function localCodexConfig(base,model,window,keyName='TOKENMANAGER_API_KEY') {
  return ['--disable','multi_agent','--disable','multi_agent_v2','--disable','goals',
    '-c','model='+JSON.stringify(model),'-c','model_provider="tokenmanager"',
    '-c','model_providers.tokenmanager.name="TokenManager"',
    '-c','model_providers.tokenmanager.base_url='+JSON.stringify(base.replace(/\/+$/,'')),
    '-c','model_providers.tokenmanager.wire_api="responses"','-c','model_providers.tokenmanager.env_key='+JSON.stringify(keyName),
    '-c','web_search="disabled"','-c','model_reasoning_summary="none"','-c','model_reasoning_effort="none"',
    '-c','model_context_window='+window,'-c','model_auto_compact_token_limit='+Math.max(1,Math.floor(window*0.8))];
}

async function main(){
  const args=process.argv.slice(2);
  if (args.length>1 || (args.length && !['--window','--exec'].includes(args[0]))) throw Error('Usage: node scripts/codex_local.mjs [--window | --exec (reads stdin)]');
  const {TOKENMANAGER_BASE_URL:base,TOKENMANAGER_MODEL:model,TOKENMANAGER_API_KEY:key}=process.env;
  const n=await discoverWindow(base,model,key);
  if(args[0]==='--window'){console.log(n);return;}
  const config=localCodexConfig(base,model,n);
  const cli=spawn('codex',['-a','on-request','-s','read-only',...config,...(args[0]==='--exec'?['exec','-']:[])],{stdio:'inherit'});
  const status=await new Promise((res,rej)=>{cli.once('error',rej);cli.once('exit',(code)=>res(code??1));});
  process.exitCode=status;
}
if(process.argv[1] && import.meta.url===pathToFileURL(process.argv[1]).href) main().catch(err=>{
  // fetch errors can carry URL details; never echo headers, network errors or CLI config.
  console.error(err instanceof TypeError ? 'TokenManager URL or secure connection failed.' : err.message);
  process.exitCode=1;
});
