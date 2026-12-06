// Client-side adapter only. Never execute a model/tool-produced command.
export class Unsupported extends Error {}
export function need(x) {
  if (!x) throw new Unsupported('invalid or unsupported protocol value');
}
const obj = (x) => x !== null && typeof x === 'object' && !Array.isArray(x);
const keyset = (x, keys) =>
  need(obj(x) && Object.keys(x).every((k) => keys.includes(k)));
const array = (a, max) => {
  need(Array.isArray(a) && a.length <= max);
  return a;
};
const nameOK = (s) => typeof s === 'string' && /^[A-Za-z0-9_-]{1,64}$/.test(s);
const text = (s) => {
  need(typeof s === 'string');
  return s;
};

// JSON.parse alone silently keeps duplicate fields. Validate container boundaries,
// key spelling, depth and size before constructing protocol objects.
export function strictJSON(s, max = 1048576) {
  need(typeof s === 'string' && Buffer.byteLength(s) <= max);
  let i = 0,
    nodes = 0;
  function ws() {
    while (i < s.length && ' \r\n\t'.includes(s[i])) i++;
  }
  function str() {
    const start = i++;
    need(s[start] === '"');
    while (i < s.length) {
      const c = s[i++];
      if (c === '"') return JSON.parse(s.slice(start, i));
      if (c === '\\') i++;
    }
    need(false);
  }
  function value(depth) {
    ws();
    need(++nodes <= 65536 && depth <= 64);
    const c = s[i];
    if (c === '"') return str();
    if (c === '[' || c === '{') {
      i++;
      ws();
      const object = c === '{',
        end = object ? '}' : ']',
        out = object ? Object.create(null) : [];
      if (s[i] === end) {
        i++;
        return out;
      }
      for (;;) {
        if (object) {
          ws();
          const k = str();
          need(!Object.hasOwn(out, k));
          ws();
          need(s[i++] === ':');
          out[k] = value(depth + 1);
        } else {
          need(out.length < 8192);
          out.push(value(depth + 1));
        }
        ws();
        if (s[i] === end) {
          i++;
          return out;
        }
        need(s[i++] === ',');
      }
    }
    const start = i;
    while (i < s.length && !' \r\n\t,]}'.includes(s[i])) i++;
    need(i > start);
    return JSON.parse(s.slice(start, i));
  }
  const out = value(0);
  ws();
  need(i === s.length);
  return out;
}

function functionTools(groups) {
  const result = [];
  for (const group of array(groups, 128)) {
    keyset(group, ['functionDeclarations']);
    for (const decl of array(group.functionDeclarations, 128)) {
      keyset(decl, [
        'name',
        'description',
        'parametersJsonSchema',
        'parameters',
      ]);
      need(
        nameOK(decl.name) &&
          result.length < 128 &&
          !result.some((t) => t.function.name === decl.name),
      );
      // SDKs submit either standard JSON Schema or the Gemini Schema type.
      // Only translate the latter's known structural keys, never arbitrary data.
      function schema(node) {
        keyset(node, [
          'type',
          'description',
          'properties',
          'items',
          'required',
          'enum',
          'nullable',
          'format',
        ]);
        const n = { ...node };
        if (n.type !== undefined) {
          text(n.type);
          n.type = n.type.toLowerCase();
          need(
            [
              'string',
              'number',
              'integer',
              'object',
              'boolean',
              'array',
            ].includes(n.type),
          );
        }
        if (n.properties !== undefined) {
          need(obj(n.properties));
          n.properties = Object.fromEntries(
            Object.entries(n.properties).map(([k, v]) => [k, schema(v)]),
          );
        }
        if (n.items !== undefined) n.items = schema(n.items);
        if (n.nullable !== undefined) {
          need(typeof n.nullable === 'boolean' && n.type);
          if (n.nullable) n.type = [n.type, 'null'];
          delete n.nullable;
        }
        return n;
      }
      need(!(decl.parameters && decl.parametersJsonSchema));
      const parameters = decl.parameters
        ? schema(decl.parameters)
        : (decl.parametersJsonSchema ?? { type: 'object', properties: {} });
      need(obj(parameters));
      result.push({
        type: 'function',
        function: {
          name: decl.name,
          description: text(decl.description ?? ''),
          parameters,
        },
      });
    }
  }
  return result;
}

export function toChat(doc, model, stream) {
  keyset(doc, [
    'contents',
    'systemInstruction',
    'generationConfig',
    'tools',
    'toolConfig',
  ]);
  const out = { model, messages: [], stream };
  if (stream) out.stream_options = { include_usage: true };
  if (doc.systemInstruction) {
    keyset(doc.systemInstruction, ['role', 'parts']);
    const parts = array(doc.systemInstruction.parts, 1024).map((p) => {
      keyset(p, ['text']);
      return { type: 'text', text: text(p.text) };
    });
    if (parts.length) out.messages.push({ role: 'system', content: parts });
  }
  let seq = 0;
  const pending = [],
    ids = new Set();
  for (const msg of array(doc.contents, 1024)) {
    keyset(msg, ['role', 'parts']);
    need(['model', 'user'].includes(msg.role ?? 'user'));
    const assistant = msg.role === 'model',
      parts = [],
      calls = [];
    let reasoning = '';
    for (const p of array(msg.parts, 1024)) {
      if (p.text !== undefined) {
        keyset(p, ['text', 'thought']);
        need(p.thought === undefined || typeof p.thought === 'boolean');
        if (p.thought) {
          need(assistant);
          reasoning += text(p.text);
        } else parts.push({ type: 'text', text: text(p.text) });
      } else if (p.inlineData) {
        keyset(p, ['inlineData']);
        keyset(p.inlineData, ['mimeType', 'data']);
        const { mimeType, data } = p.inlineData;
        need(!assistant && ['image/png', 'image/jpeg', 'image/webp', 'image/gif', 'video/mp4'].includes(mimeType));
        need(typeof data === 'string' && data.length > 0 && !/[^A-Za-z0-9+/=]/.test(data));
        const type = mimeType === 'video/mp4' ? 'video_url' : 'image_url';
        parts.push({ type, [type]: { url: 'data:' + mimeType + ';base64,' + data } });
      } else if (p.functionCall) {
        keyset(p, ['functionCall', 'thoughtSignature']);
        // The CLI adds this literal marker to unsigned Chat-derived tool history.
        // It isn't an upstream signature; opaque real signatures cannot be translated.
        need(
          p.thoughtSignature === undefined ||
            p.thoughtSignature === 'skip_thought_signature_validator',
        );
        const f = p.functionCall;
        keyset(f, ['id', 'name', 'args']);
        need(
          assistant &&
            nameOK(f.name) &&
            obj(f.args ?? {}) &&
            calls.length < 128,
        );
        const id = f.id ?? 'gemini_call_' + ++seq;
        need(
          typeof id === 'string' &&
            id.length > 0 &&
            id.length <= 256 &&
            !ids.has(id),
        );
        ids.add(id);
        calls.push({
          id,
          type: 'function',
          function: { name: f.name, arguments: JSON.stringify(f.args ?? {}) },
        });
      } else if (p.functionResponse) {
        keyset(p, ['functionResponse']);
        const f = p.functionResponse;
        keyset(f, ['id', 'name', 'response']);
        need(!assistant && !parts.length && obj(f.response) && nameOK(f.name));
        const candidates = pending.filter(
          (c) =>
            c.function.name === f.name && (f.id === undefined || f.id === c.id),
        );
        need(candidates.length === 1);
        const c = candidates[0];
        pending.splice(pending.indexOf(c), 1);
        out.messages.push({
          role: 'tool',
          tool_call_id: c.id,
          content: JSON.stringify(f.response),
        });
      } else need(false);
    }
    if (parts.length || calls.length || reasoning) {
      need(!pending.length);
      const message = {
        role: assistant ? 'assistant' : 'user',
        content: parts.length ? parts : null,
      };
      if (calls.length) {
        message.tool_calls = calls;
        pending.push(...calls);
      }
      if (reasoning) message.reasoning_content = reasoning;
      out.messages.push(message);
    }
  }
  need(out.messages.length && out.messages.length <= 1024 && !pending.length);
  if (doc.tools) out.tools = functionTools(doc.tools);
  if (doc.toolConfig) {
    keyset(doc.toolConfig, ['functionCallingConfig']);
    const f = doc.toolConfig.functionCallingConfig;
    keyset(f, ['mode', 'allowedFunctionNames']);
    if (f.allowedFunctionNames !== undefined) {
      need(
        f.mode === 'ANY' &&
          array(f.allowedFunctionNames, 1).length === 1 &&
          nameOK(f.allowedFunctionNames[0]),
      );
      out.tool_choice = {
        type: 'function',
        function: { name: f.allowedFunctionNames[0] },
      };
    } else {
      const modes = { AUTO: 'auto', NONE: 'none', ANY: 'required' };
      need(Object.hasOwn(modes, f.mode));
      out.tool_choice = modes[f.mode];
    }
  }
  const g = doc.generationConfig ?? {};
  keyset(g, [
    'temperature',
    'topP',
    'topK',
    'maxOutputTokens',
    'stopSequences',
    'candidateCount',
    'thinkingConfig',
  ]);
  need(g.candidateCount === undefined || g.candidateCount === 1);
  for (const [a, b] of [
    ['temperature', 'temperature'],
    ['topP', 'top_p'],
    ['topK', 'top_k'],
    ['maxOutputTokens', 'max_tokens'],
    ['stopSequences', 'stop'],
  ])
    if (g[a] !== undefined) out[b] = g[a];
  if (g.thinkingConfig !== undefined) {
    keyset(g.thinkingConfig, ['includeThoughts']);
    need(typeof g.thinkingConfig.includeThoughts === 'boolean');
  }
  return out;
}

export function usage(u) {
  if (!u) return undefined;
  need(
    [u.prompt_tokens, u.completion_tokens].every(
      (v) => Number.isSafeInteger(v) && v >= 0,
    ),
  );
  need(
    u.total_tokens === undefined ||
      (Number.isSafeInteger(u.total_tokens) &&
        u.total_tokens === u.prompt_tokens + u.completion_tokens),
  );
  return {
    promptTokenCount: u.prompt_tokens,
    candidatesTokenCount: u.completion_tokens,
    ...(u.total_tokens === undefined
      ? {}
      : { totalTokenCount: u.total_tokens }),
  };
}
export class Stream {
  constructor(model, thoughts) {
    this.model = model;
    this.thoughts = thoughts;
    this.calls = new Map();
    this.finished = false;
    this.usage = undefined;
    this.callBytes = 0;
  }
  event(chunk) {
    need(
      !chunk.error && Array.isArray(chunk.choices) && chunk.choices.length <= 1,
    );
    if (chunk.usage) this.usage = usage(chunk.usage);
    const c = chunk.choices[0];
    if (!c) return null;
    need(c.index === 0 && !this.finished);
    const d = c.delta ?? c.message;
    need(obj(d));
    const parts = [];
    need(!d.refusal && !d.function_call && !d.audio && !d.reasoning_details);
    if (this.thoughts) {
      const r = d.reasoning_content ?? d.reasoning ?? d.reasoning_text;
      if (r) parts.push({ text: text(r), thought: true });
    }
    if (d.content) parts.push({ text: text(d.content) });
    for (const [n, c0] of array(d.tool_calls ?? [], 128).entries()) {
      const i = c0.index ?? (c.message ? n : null);
      need(Number.isInteger(i) && i >= 0 && i < 128);
      const call = this.calls.get(i) ?? { id: '', name: '', args: '' };
      need(!c0.type || c0.type === 'function');
      for (const [s, k] of [
        [c0.id, 'id'],
        [c0.function?.name, 'name'],
        [c0.function?.arguments, 'args'],
      ]) {
        if (s) {
          text(s);
          this.callBytes += Buffer.byteLength(s);
          need(this.callBytes <= 1048576);
          call[k] += s;
        }
      }
      this.calls.set(i, call);
    }
    let finish;
    if (c.finish_reason) {
      if (c.finish_reason === 'tool_calls') {
        need(this.calls.size > 0);
        const ids = new Set();
        for (let i = 0; i < this.calls.size; i++) {
          const f = this.calls.get(i);
          need(f && f.id && !ids.has(f.id) && nameOK(f.name));
          ids.add(f.id);
          const args = strictJSON(f.args);
          need(obj(args));
          parts.push({ functionCall: { id: f.id, name: f.name, args } });
        }
      } else need(!this.calls.size);
      const reasons = {
        tool_calls: 'STOP',
        stop: 'STOP',
        length: 'MAX_TOKENS',
        content_filter: 'SAFETY',
      };
      need(Object.hasOwn(reasons, c.finish_reason));
      finish = reasons[c.finish_reason];
      this.finished = true;
    }
    return parts.length || finish
      ? {
          candidates: [
            {
              index: 0,
              content: { role: 'model', parts },
              ...(finish ? { finishReason: finish } : {}),
            },
          ],
          modelVersion: this.model,
        }
      : null;
  }
}
