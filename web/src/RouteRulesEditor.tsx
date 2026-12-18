import { useEffect, useState } from 'react';
import {
  type RouteRule,
  type APIKeyResource,
  listAPIKeys,
  listAPIKeyGroups,
  type APIKeyGroup,
  explainRouting,
  adminErrorMessage,
} from './adminApi';

const endpoints = [
  ['chat_completions', 'Chat Completions'],
  ['responses', 'Responses'],
  ['messages', 'Claude Messages'],
];
type Target = { id: string; name: string };
export default function RouteRulesEditor({
  rules,
  change,
  targets,
  savedID,
  disabled,
}: {
  rules: RouteRule[];
  change: (r: RouteRule[]) => void;
  targets: Target[];
  savedID?: string;
  disabled: boolean;
}) {
  const [groups, setGroups] = useState<APIKeyGroup[]>([]);
  const [trialCaps, setTrialCaps] = useState<string[]>([]);
  const [keys, setKeys] = useState<APIKeyResource[]>([]),
    [error, setError] = useState('');
  const [key, setKey] = useState(''),
    [endpoint, setEndpoint] = useState('chat_completions'),
    [tokens, setTokens] = useState('1');
  const [trial, setTrial] = useState<Awaited<ReturnType<typeof explainRouting>> | null>(null),
    [busy, setBusy] = useState(false);
  useEffect(() => {
    let live = true;
    listAPIKeyGroups()
      .then((items) => {
        if (live) setGroups(items);
      })
      .catch((e) => {
        if (live) setError(adminErrorMessage(e));
      });
    listAPIKeys()
      .then((items) => {
        if (live) {
          setKeys(items);
          setKey(items[0]?.id ?? '');
        }
      })
      .catch((e) => {
        if (live) setError(adminErrorMessage(e));
      });
    return () => {
      live = false;
    };
  }, []);
  const update = (i: number, p: Partial<RouteRule>) =>
    change(rules.map((r, j) => (i === j ? { ...r, ...p } : r)));
  const keyOptions = keys.map((k) => (
    <option key={k.id} value={k.id}>
      {k.name}
    </option>
  ));
  const endpointOptions = endpoints.map(([id, name]) => (
    <option key={id} value={id}>
      {name}
    </option>
  ));
  async function run() {
    setBusy(true);
    setError('');
    setTrial(null);
    try {
      setTrial(await explainRouting(savedID!, key, endpoint, Number(tokens), trialCaps));
    } catch (e) {
      setError(adminErrorMessage(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="route-rule-list">
      {rules.map((r, i) => (
        <fieldset className="route-rule" disabled={disabled} key={i}>
          <legend>规则 {i + 1}</legend>
          <label className="form-field">
            Key
            <select value={r.key_id ?? ''} onChange={(e) => update(i, { key_id: e.target.value })}>
              <option value="">全部</option>
              {r.key_id && !keys.some((k) => k.id === r.key_id) && (
                <option value={r.key_id}>{r.key_id}</option>
              )}
              {keyOptions}
            </select>
          </label>
          <label className="form-field">
            协议
            <select
              value={r.protocol ?? ''}
              onChange={(e) => update(i, { protocol: e.target.value, endpoint: '' })}
            >
              <option value="">全部</option>
              <option value="openai">OpenAI</option>
              <option value="claude">Claude</option>
            </select>
          </label>
          <label className="form-field">
            端点
            <select
              value={r.endpoint ?? ''}
              onChange={(e) => update(i, { endpoint: e.target.value })}
            >
              <option value="">全部</option>
              {endpoints
                .filter(([id]) => !r.protocol || (r.protocol === 'claude') === (id === 'messages'))
                .map(([id, name]) => (
                  <option key={id} value={id}>
                    {name}
                  </option>
                ))}
            </select>
          </label>
          <label className="form-field">
            最少 Token
            <input
              type="number"
              min="0"
              value={r.min_tokens || ''}
              onChange={(e) => update(i, { min_tokens: Number(e.target.value) })}
            />
          </label>
          <label className="form-field">
            最多 Token
            <input
              type="number"
              min={r.min_tokens || 0}
              value={r.max_tokens || ''}
              onChange={(e) => update(i, { max_tokens: Number(e.target.value) })}
            />
          </label>
          <label className="form-field">
            Key 分组
            <select
              value={r.key_group ?? ''}
              onChange={(e) => update(i, { key_group: e.target.value })}
            >
              <option value="">全部</option>
              {r.key_group && !groups.some((g) => g.id === r.key_group) && (
                <option value={r.key_group}>{r.key_group}</option>
              )}
              {groups.map((g) => (
                <option key={g.id} value={g.id}>
                  {g.name}
                </option>
              ))}
            </select>
          </label>
          <label className="form-field">
            目标标签
            <TagInput
              values={r.target_tags ?? []}
              change={(tags) => update(i, { target_tags: tags })}
            />
          </label>
          <Caps
            label="请求包含"
            values={r.capabilities ?? []}
            change={(v) => update(i, { capabilities: v })}
          />
          <Caps
            label="目标须支持"
            values={r.required_capabilities ?? []}
            change={(v) => update(i, { required_capabilities: v })}
            target
          />
          <div className="rule-targets">
            {r.target_ids.some((id) => !targets.some((t) => t.id === id)) && (
              <button
                type="button"
                className="text-button"
                disabled={disabled}
                onClick={() =>
                  update(i, {
                    target_ids: r.target_ids.filter((id) => targets.some((t) => t.id === id)),
                  })
                }
              >
                清除失效目标
              </button>
            )}
            {targets.map((t) => (
              <label key={t.id}>
                <input
                  type="checkbox"
                  checked={r.target_ids.includes(t.id)}
                  onChange={(e) =>
                    update(i, {
                      target_ids: e.target.checked
                        ? [...r.target_ids, t.id]
                        : r.target_ids.filter((id) => id !== t.id),
                    })
                  }
                />
                {t.name}
              </label>
            ))}
          </div>
          <div className="rule-actions">
            <button
              className="button button--secondary"
              type="button"
              disabled={i === 0}
              onClick={() => {
                const next = [...rules];
                [next[i - 1], next[i]] = [next[i], next[i - 1]];
                change(next);
              }}
            >
              上移
            </button>
            <button
              className="button button--secondary"
              type="button"
              onClick={() => change(rules.filter((_, j) => i !== j))}
            >
              移除规则
            </button>
          </div>
        </fieldset>
      ))}
      <div>
        <button
          className="button button--secondary"
          type="button"
          disabled={disabled || rules.length >= 32 || !targets.length}
          onClick={() => change([...rules, { target_ids: targets.map((t) => t.id) }])}
        >
          添加规则
        </button>
      </div>
      {savedID && (
        <fieldset disabled={busy || disabled} className="route-rule">
          <legend>试算已保存规则</legend>
          <Caps
            label="请求能力"
            values={trialCaps}
            change={(v) => {
              setTrialCaps(v);
              setTrial(null);
            }}
          />
          <label className="form-field">
            Key
            <select
              value={key}
              onChange={(e) => {
                setKey(e.target.value);
                setTrial(null);
              }}
            >
              {keyOptions}
            </select>
          </label>
          <label className="form-field">
            端点
            <select
              value={endpoint}
              onChange={(e) => {
                setEndpoint(e.target.value);
                setTrial(null);
              }}
            >
              {endpointOptions}
            </select>
          </label>
          <label className="form-field">
            估算 Token
            <input
              type="number"
              min="0"
              value={tokens}
              onChange={(e) => {
                setTokens(e.target.value);
                setTrial(null);
              }}
            />
          </label>
          <div className="rule-actions">
            <button
              type="button"
              className="button button--secondary"
              disabled={!key || !Number.isSafeInteger(Number(tokens)) || Number(tokens) < 0}
              onClick={run}
            >
              试算
            </button>
          </div>
          {trial && (
            <div className="rule-targets" role="status">
              {trial.reason === 'key_ineligible'
                ? 'Key 无访问权限'
                : trial.reason === 'no_targets'
                  ? '无可用目标'
                  : trial.rule
                    ? '命中规则 ' + trial.rule
                    : '默认路由'}
              {trial.targets.map((t) => (
                <div key={t.id}>
                  {targets.find((o) => o.id === t.id)?.name ?? t.id} · 并发 {t.limit}
                </div>
              ))}
            </div>
          )}
        </fieldset>
      )}
      {error && <p role="alert">{error}</p>}
    </div>
  );
}

function Caps({
  label,
  values,
  change,
  target = false,
}: {
  label: string;
  values: string[];
  change: (v: string[]) => void;
  target?: boolean;
}) {
  const choices = target
    ? {
        streaming: '流式',
        tool_calling: '工具',
        vision: '图片',
        video: '视频',
        chat_completions: '对话',
      }
    : { streaming: '流式', tool_calling: '工具' };
  return (
    <fieldset className="rule-targets">
      <legend>{label}</legend>
      {Object.entries(choices).map(([k, name]) => (
        <label key={k}>
          <input
            type="checkbox"
            checked={values.includes(k)}
            onChange={(e) =>
              change(e.target.checked ? [...values, k] : values.filter((v) => v !== k))
            }
          />
          {name}
        </label>
      ))}
    </fieldset>
  );
}

function TagInput({ values, change }: { values: string[]; change: (v: string[]) => void }) {
  const [text, setText] = useState(values.join(', '));
  const split = (raw: string) =>
    raw
      .split(/[,，]/)
      .map((t) => t.trim())
      .filter(Boolean);
  useEffect(() => {
    if (split(text).join(',') !== values.join(',')) setText(values.join(', '));
  }, [text, values]);
  return (
    <input
      value={text}
      placeholder="gpu, long-context"
      onChange={(e) => {
        setText(e.target.value);
        change(split(e.target.value));
      }}
    />
  );
}
