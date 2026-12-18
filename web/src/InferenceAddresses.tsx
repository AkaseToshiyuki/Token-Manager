import { useRef, useState } from 'react';
import { Copy } from 'lucide-react';
import type { APIKeyScope, InferenceListeners } from './adminApi';

function BaseAddress({ name, base }: { name: string; base: string }) {
  const text = useRef<HTMLElement>(null);
  const [status, setStatus] = useState('');
  async function copy() {
    try {
      await navigator.clipboard.writeText(base);
      setStatus('已复制');
    } catch {
      if (text.current) window.getSelection()?.selectAllChildren(text.current);
      setStatus('请手动复制');
    }
  }
  return (
    <>
      <dt>Base URL</dt>
      <dd className="inference-base">
        <code ref={text}>{base}</code>
        <button
          type="button"
          aria-label={'复制 ' + name + ' Base URL'}
          title="复制 Base URL"
          onClick={copy}
          onBlur={() => setStatus('')}
        >
          <Copy size={14} />
        </button>
        <small role="status">{status}</small>
      </dd>
    </>
  );
}

export default function InferenceAddresses({
  listeners,
  scopes,
}: {
  listeners: InferenceListeners | undefined | null;
  scopes?: APIKeyScope[];
}) {
  return (
    <section className="inference-addresses" aria-label="模型调用地址">
      <h3>模型调用地址</h3>
      {listeners ? (
        (['openai', 'claude'] as const).map((scope) => {
          const ep = listeners[scope];
          const name = scope === 'openai' ? 'OpenAI' : 'Claude';
          if (!ep) return <p key={scope}>{name}：未启用监听</p>;
          const loopback =
            ep.host === 'localhost' ||
            ep.host === '::1' ||
            ep.host === '[::1]' ||
            ep.host.startsWith('127.');
          let host = ep.host || window.location.hostname;
          if (host.includes(':') && !host.startsWith('[')) host = '[' + host + ']';
          const origin = 'http://' + host + ':' + ep.port;
          const base = scope === 'openai' ? origin + '/v1' : origin;
          const path = scope === 'openai' ? '/v1/chat/completions' : '/v1/messages';
          return (
            <div className="inference-address" key={scope}>
              <header>
                <strong>{name}</strong>
                {scopes && (
                  <small>{scopes.includes(scope) ? '此 Key 已开通' : '此 Key 未开通'}</small>
                )}
                {loopback && <small>本机地址</small>}
              </header>
              <dl>
                <BaseAddress key={base} name={name} base={base} />
                <dt>POST</dt>
                <dd>
                  <code>
                    {origin}
                    <wbr />
                    {path}
                  </code>
                </dd>
                {scope === 'openai' && (
                  <>
                    <dt>Codex</dt>
                    <dd>
                      <code>
                        {base}
                        <wbr />
                        /responses
                      </code>
                    </dd>
                    <dt>速度统计</dt>
                    <dd>
                      <code>
                        {base}
                        <wbr />
                        /stats?model={'{模型 ID}'}
                      </code>
                    </dd>
                  </>
                )}
              </dl>
            </div>
          );
        })
      ) : (
        <p>{listeners === undefined ? '正在读取调用地址…' : '调用地址暂不可用，请刷新重试。'}</p>
      )}
    </section>
  );
}
