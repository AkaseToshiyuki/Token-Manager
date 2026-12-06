import assert from 'node:assert/strict';
import test from 'node:test';
import { strictJSON, Stream, toChat, usage } from './gemini_wire.mjs';

test('reject duplicates including escaped keys, invalid syntax and deep inputs', () => {
  for (const s of [
    '{"x":1,"\\u0078":1}',
    '{"a":[{"x":0,"x":1}]}',
    '[]x',
    '[1,]',
    '['.repeat(70) + '0' + ']'.repeat(70),
  ]) {
    assert.throws(() => strictJSON(s));
  }
  const p = strictJSON('{"__proto__":{"role":"owner"},"a":["\\"","six"]}');
  assert.equal(Object.getPrototypeOf(p), null);
  assert.equal(p.a[0], '"');
  assert.equal({}.role, undefined);
});
test('native functions, sampling, tool result id and false history are distinguished', () => {
  const doc = {
    systemInstruction: { parts: [{ text: 'system' }] },
    contents: [
      { role: 'user', parts: [{ text: 'add' }] },
      {
        role: 'model',
        parts: [
          {
            thoughtSignature: 'skip_thought_signature_validator',
            functionCall: { id: 'abc', name: 'fixture', args: { a: 2 } },
          },
        ],
      },
      {
        role: 'user',
        parts: [
          {
            functionResponse: {
              id: 'abc',
              name: 'fixture',
              response: { result: 3 },
            },
          },
        ],
      },
    ],
    generationConfig: { topK: 64, maxOutputTokens: 128 },
    tools: [
      {
        functionDeclarations: [
          {
            name: 'fixture',
            parameters: {
              type: 'OBJECT',
              properties: { a: { type: 'INTEGER' } },
            },
          },
        ],
      },
    ],
  };
  const out = toChat(doc, 'logical/chat', true);
  assert.equal(out.top_k, 64);
  assert.equal(out.max_tokens, 128);
  assert.equal(out.messages.at(-1).tool_call_id, 'abc');
  assert.equal(out.tools[0].function.parameters.properties.a.type, 'integer');
  const bad = structuredClone(doc);
  bad.contents[2].parts[0].functionResponse.id = 'unrelated';
  assert.throws(() => toChat(bad, 'x', true));
  const signed = structuredClone(doc);
  signed.contents[1].parts[0].thoughtSignature = 'opaque';
  assert.throws(() => toChat(signed, 'x', true));
  for (const extra of [
    { tools: [{ googleSearch: {} }] },
    { cachedContent: 'foreign' },
    { generationConfig: { thinkingBudget: 12 } },
    { contents: [{ role: 'user', parts: [{ fileData: {} }] }] },
  ]) {
    assert.throws(() => toChat({ ...doc, ...extra }, 'x', false));
  }
});
test('fragmented native functions produce parsed objects only after completion; usage remains factual', () => {
  const state = new Stream('logical/chat', true);
  const event = (d, f) =>
    state.event({
      choices: [{ index: 0, delta: d, finish_reason: f ?? null }],
    });
  assert.deepEqual(
    event({ reasoning_content: 'summary' }).candidates[0].content.parts,
    [{ text: 'summary', thought: true }],
  );
  assert.equal(
    event({
      tool_calls: [
        {
          index: 0,
          id: 'c',
          function: { name: 'fixture', arguments: '{"n":' },
        },
      ],
    }),
    null,
  );
  const end = event(
    { tool_calls: [{ index: 0, function: { arguments: '3}' } }] },
    'tool_calls',
  );
  assert.deepEqual(
    JSON.parse(JSON.stringify(end.candidates[0].content.parts)),
    [{ functionCall: { id: 'c', name: 'fixture', args: { n: 3 } } }],
  );
  assert.equal(end.candidates[0].finishReason, 'STOP');
  assert.deepEqual(
    usage({ prompt_tokens: 4, completion_tokens: 2, total_tokens: 6 }),
    { promptTokenCount: 4, candidatesTokenCount: 2, totalTokenCount: 6 },
  );
  assert.equal(usage(undefined), undefined);
  assert.throws(() => usage({ prompt_tokens: -1 }));
  assert.deepEqual(usage({ prompt_tokens: 4, completion_tokens: 2 }), {
    promptTokenCount: 4,
    candidatesTokenCount: 2,
  });
});

test('inline images and MP4 follow text in original order and require a user message', () => {
  const parts = [{ text: 'fixture' }, { inlineData: { mimeType: 'image/png', data: 'AAAA' } }, { inlineData: { mimeType: 'video/mp4', data: 'AAAA' } }];
  const chat = toChat({ contents: [{ role: 'user', parts }] }, 'local', true);
  assert.deepEqual(chat.messages[0].content.map(p => p.type), ['text', 'image_url', 'video_url']);
  assert.throws(() => toChat({ contents: [{ role: 'model', parts }] }, 'local', false));
});
