// Generate an isolated Codex provider profile. Never copy credentials into it.
import { mkdir, writeFile } from 'node:fs/promises';
import { resolve, join } from 'node:path';
import { pathToFileURL } from 'node:url';
import { discoverModel } from './model_discovery.mjs';

export function codexProfile(base, entry, catalog) {
  const url = new URL(base);
  if (
    url.username ||
    url.password ||
    url.search ||
    url.hash ||
    !/^\/v1\/?$/.test(url.pathname) ||
    !['http:', 'https:'].includes(url.protocol)
  )
    throw Error('Expected a provider URL ending in /v1.');
  if (
    !entry?.id ||
    /[\x00-\x1f\x7f]/.test(entry.id) ||
    !Number.isSafeInteger(entry.context_length) ||
    entry.context_length < 1
  )
    throw Error('Invalid model metadata.');
  const window = entry.context_length;
  const config = [
    'model_provider = "tokenmanager"',
    'model = ' + JSON.stringify(entry.id),
    'model_catalog_json = ' + JSON.stringify(catalog),
    'model_context_window = ' + window,
    'model_auto_compact_token_limit = ' + Math.max(1, Math.floor(window * 0.8)),
    'model_reasoning_summary = "none"',
    'model_reasoning_effort = "medium"',
    'web_search = "disabled"',
    '',
    '[model_providers.tokenmanager]',
    'name = "TokenManager"',
    'base_url = ' + JSON.stringify(url.href.replace(/\/$/, '')),
    'wire_api = "responses"',
    'env_key = "TOKENMANAGER_API_KEY"',
    'supports_websockets = false',
    '',
  ].join('\n');
  const models = [
    {
      slug: entry.id,
      display_name: entry.id,
      description: 'TokenManager · ' + entry.id,
      visibility: 'list',
      supported_in_api: true,
      priority: 1,
      context_window: window,
      max_context_window: window,
      input_modalities:
        entry.supports_vision === true ? ['text', 'image'] : ['text'],
      default_reasoning_level: 'medium',
      supported_reasoning_levels: [
        'none',
        'low',
        'medium',
        'high',
        'xhigh',
      ].map((effort) => ({ effort, description: effort })),
      default_reasoning_summary: 'none',
      support_verbosity: false,
      shell_type: 'unified_exec',
      apply_patch_tool_type: 'freeform',
      truncation_policy: { mode: 'tokens', limit: Math.min(10000, window) },
      experimental_supported_tools: [],
      supports_search_tool: false,
      base_instructions:
        'You are a coding assistant. Follow user instructions, respect workspace permissions, and verify changes.',
    },
  ];
  return { config, catalog: JSON.stringify({ models }, null, 2) + '\n' };
}
async function main() {
  if (process.argv.length !== 3)
    throw Error('Usage: node scripts/codex_profile.mjs NEW_DIRECTORY');
  const {
    TOKENMANAGER_BASE_URL: base,
    TOKENMANAGER_API_KEY: key,
    TOKENMANAGER_MODEL: model,
  } = process.env;
  const entry = await discoverModel(base, model, key);
  const dir = resolve(process.argv[2]),
    file = join(dir, 'models.json');
  const profile = codexProfile(base, entry, file);
  await mkdir(dir, { mode: 0o700 });
  await writeFile(file, profile.catalog, { flag: 'wx', mode: 0o600 });
  await writeFile(join(dir, 'config.toml'), profile.config, {
    flag: 'wx',
    mode: 0o600,
  });
}
if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href)
  main().catch(() => {
    console.error(
      'Cannot create Codex profile. Check the new directory, model grant and secure provider URL.',
    );
    process.exitCode = 1;
  });
