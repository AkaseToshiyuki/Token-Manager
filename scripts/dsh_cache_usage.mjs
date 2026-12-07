// Preserve OpenAI's distinction between a measured zero and absent cache usage
// across the installed pi-ai and DSH adapters. Re-run after a supported reinstall.
import {createHash, randomUUID} from 'node:crypto';
import {readFileSync, realpathSync, renameSync, statSync, writeFileSync, rmSync} from 'node:fs';
import {homedir} from 'node:os';
import {join} from 'node:path';

const modules = process.argv[2] ?? join(process.env.DSH_HOME ?? join(homedir(), '.dsh'), 'profiles', 'node_modules');
const fixes = [
  {
    file: '@earendil-works/pi-ai/dist/api/openai-completions.js',
    original: '1e2097ced37cf0e21aa5711297eecc77916de8a4ed81a9019bc7d97b22825fa3',
    replacements: [
      ['        cacheRead: cacheReadTokens,', '        reportedZeroRead: (rawUsage.prompt_tokens_details?.cached_tokens ?? rawUsage.prompt_cache_hit_tokens ?? rawUsage.cached_tokens) === 0,\n        cacheRead: cacheReadTokens,'],
      ['        cacheWrite: cacheWriteTokens,', '        reportedZeroWrite: rawUsage.prompt_tokens_details?.cache_write_tokens === 0,\n        cacheWrite: cacheWriteTokens,'],
    ],
  }, {
    file: '@deepseek-ai/dsh-llm-pi-ai/lib/index.js',
    original: '1f787eb5cd3d0308e7a2563cdb2b8cc2c1fc153fe06b55d39439fb2446059483',
    replacements: [
      ['...usage.cacheRead > 0 ?', '...(usage.cacheRead > 0 || usage.reportedZeroRead) ?'],
      ['...usage.cacheWrite > 0 ?', '...(usage.cacheWrite > 0 || usage.reportedZeroWrite) ?'],
    ],
  },
];
const checksum = data => createHash('sha256').update(data).digest('hex');
const changes = [];
for (const {file, original, replacements} of fixes) {
  const path = realpathSync(join(modules, file));
  const source = readFileSync(path, 'utf8');
  let pristine = source;
  for (const [before, after] of replacements) pristine = pristine.replace(after, before);
  if (checksum(pristine) !== original) throw new Error('不支持的 DSH 组件版本：' + file);
  let updated = pristine;
  for (const [before, after] of replacements) updated = updated.replace(before, after);
  if (source !== updated) changes.push({path, source, updated});
}
for (const {path, source, updated} of changes) {
  const tmp = path + '.' + randomUUID();
  try {
    writeFileSync(tmp, updated, {flag: 'wx', mode: statSync(path).mode & 0o777});
    if (readFileSync(path, 'utf8') !== source) throw new Error('组件在安装期间发生变动：' + path);
    renameSync(tmp, path);
  } finally {
    rmSync(tmp, {force: true});
  }
}
console.log(changes.length ? 'DSH 缓存计量修复已安装，重启 DSH 后生效。' : 'DSH 缓存计量修复已安装。');
