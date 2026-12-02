import type { APIKeyScope, InferenceListeners } from './adminApi';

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
      {listeners && (
        <p>
          下列为网关原生 HTTP 直连地址，不加密传输。远程客户端请使用部署者确认的 HTTPS 推理入口。
        </p>
      )}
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
            <div key={scope}>
              <strong>{name}</strong>
              {scopes && (
                <small> · {scopes.includes(scope) ? '此 Key 已开通' : '此 Key 未开通'}</small>
              )}
              {!ep.host && (
                <p>
                  按当前管理页主机名和推理监听端口推导，未验证可达性。经反向代理时应以部署者确认的
                  TLS Base URL 为准。
                </p>
              )}
              {loopback && (
                <p>
                  仅在网关本机或已配置的本地隧道使用；在另一台机器上，此回环地址指向那台机器自身。
                </p>
              )}
              <div>
                Base URL：<code>{base}</code>
              </div>
              <div>
                POST：<code>{origin + path}</code>
              </div>
            </div>
          );
        })
      ) : (
        <p>{listeners === undefined ? '正在读取调用地址…' : '调用地址暂不可用，请刷新重试。'}</p>
      )}
    </section>
  );
}
