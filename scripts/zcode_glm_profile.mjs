import { open, unlink } from 'node:fs/promises';
import { pathToFileURL } from 'node:url';
import { discoverModel } from './model_discovery.mjs';

export async function writeGLMProfile(path, base, modelId, key) {
  const model = await discoverModel(base, modelId, key);
  const contextWindow = model.context_length;
  if (contextWindow < 2) throw Error('Model window is too small for generation.');
  const providerId = 'tokenmanager';
  const profile = {
    schemaVersion: 1,
    config: {
      providerConfigRules: {
        providerRules: [{
          providerId, providerName: 'TokenManager',
          config: {
            group: 'standard-personal',
            access: { type: 'api-key', apiKey: key },
            api: { type: 'openai-chat-completions', baseUrl: base.replace(/\/$/, '') },
            personalModelIds: [modelId],
          },
        }],
      },
      modelConfigRules: {
        providerModelRules: [{
          providerId, modelId,
          config: {
            properties: {
              contextWindow,
              inputFormat: {
                supportsImage: model.supports_vision === true,
                supportsVideo: model.supports_video === true,
              },
            },
            optionSpecs: {
              reasoningLevel: { values: ['disabled', 'low', 'medium', 'high', 'max'] },
              maxOutputTokens: { max: Math.min(32768, Math.floor(contextWindow / 2)) },
            },
          },
        }],
        manualProviderModelRules: [],
      },
      defaultModelSelection: { providerId, modelId, options: { reasoningLevel: 'high' } },
    },
  };
  const file = await open(path, 'wx', 0o600);
  try {
    await file.writeFile(JSON.stringify(profile, null, 2) + '\n');
  } catch (err) {
    await unlink(path);
    throw err;
  } finally {
    await file.close();
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    if (process.argv.length !== 3) throw Error('Usage: node scripts/zcode_glm_profile.mjs <new-profile.json>');
    const { TOKENMANAGER_BASE_URL, TOKENMANAGER_MODEL, TOKENMANAGER_API_KEY } = process.env;
    await writeGLMProfile(process.argv[2], TOKENMANAGER_BASE_URL, TOKENMANAGER_MODEL, TOKENMANAGER_API_KEY);
  } catch (err) {
    console.error(err instanceof TypeError ? 'Invalid gateway URL or connection failed.' : err.message);
    process.exitCode = 1;
  }
}
