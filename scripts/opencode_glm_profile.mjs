import { writeFile } from 'node:fs/promises';
import { pathToFileURL } from 'node:url';
import { discoverModel } from './model_discovery.mjs';

export async function writeOpenCodeGLMProfile(path, base, modelID, key) {
  const model = await discoverModel(base, modelID, key);
  const window = model.context_length;
  if (window < 2) throw Error('Model window is too small for generation.');
  const image = model.supports_vision === true;
  const id = 'tokenmanager/' + modelID;
  const config = {
    model: id,
    small_model: id,
    provider: {
      tokenmanager: {
        npm: '@ai-sdk/openai-compatible',
        name: 'TokenManager',
        options: {
          baseURL: base.replace(/\/$/, ''),
          apiKey: '{env:TOKENMANAGER_API_KEY}',
          includeUsage: true,
        },
        models: {
          [modelID]: {
            name: modelID,
            limit: { context: window, output: Math.min(32768, Math.floor(window / 2)) },
            attachment: image,
            modalities: { input: image ? ['text', 'image'] : ['text'], output: ['text'] },
            reasoning: true,
            interleaved: { field: 'reasoning_content' },
            options: { reasoningEffort: 'high' },
            variants: {
              off: { reasoningEffort: 'none' },
              low: { reasoningEffort: 'low' },
              medium: { reasoningEffort: 'medium' },
              high: { reasoningEffort: 'high' },
              max: { reasoningEffort: 'max' },
            },
          },
        },
      },
    },
  };
  await writeFile(path, JSON.stringify(config, null, 2) + '\n', { flag: 'wx', mode: 0o600 });
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    if (process.argv.length !== 3) throw Error('Usage: node scripts/opencode_glm_profile.mjs <new-profile.json>');
    const { TOKENMANAGER_BASE_URL, TOKENMANAGER_MODEL, TOKENMANAGER_API_KEY } = process.env;
    await writeOpenCodeGLMProfile(process.argv[2], TOKENMANAGER_BASE_URL, TOKENMANAGER_MODEL, TOKENMANAGER_API_KEY);
  } catch (err) {
    console.error(err instanceof TypeError ? 'Invalid gateway URL or connection failed.' : err.message);
    process.exitCode = 1;
  }
}
