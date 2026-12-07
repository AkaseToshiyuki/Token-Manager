import { usePagePolling, withSignal } from './pagePolling';
import { useState } from 'react';
import {
  adminErrorMessage,
  createAPIKeyGroup,
  listAPIKeyGroups,
  updateAPIKeyGroup,
  type APIKeyGroup,
  type APIKeyLimits,
  type APIKeyResource,
} from './adminApi';

const fields = [
  ['max_concurrency', '最大并发'],
  ['requests_per_minute', '每分钟请求'],
  ['tokens_per_minute', '每分钟 Token'],
  ['daily_token_limit', '每日 Token'],
  ['monthly_token_limit', '每月 Token'],
] as const;
type LimitAction = { action: 'keep' | 'set' | 'clear'; value: string };

function GroupEditor({
  group,
  groups,
  keys,
  busy,
  onChange,
}: {
  group: APIKeyGroup;
  groups: APIKeyGroup[];
  keys: APIKeyResource[];
  busy: boolean;
  onChange: (change: Parameters<typeof updateAPIKeyGroup>[1]) => Promise<void>;
}) {
  const [name, setName] = useState(group.name);
  const [members, setMembers] = useState(group.member_ids);
  const [limits, setLimits] = useState<Partial<Record<keyof APIKeyLimits, LimitAction>>>({});
  const [error, setError] = useState('');
  const occupied = new Set(
    groups.filter((item) => item.id !== group.id).flatMap((item) => item.member_ids),
  );
  const applyLimits = () => {
    const patch: Partial<APIKeyLimits> = {};
    for (const [field] of fields) {
      const input = limits[field];
      if (!input || input.action === 'keep') continue;
      if (input.action === 'clear') patch[field] = null;
      else {
        const value = Number(input.value);
        if (!Number.isSafeInteger(value) || value < 1) {
          setError('限额必须是正整数。');
          return;
        }
        patch[field] = value;
      }
    }
    if (!Object.keys(patch).length) {
      setError('请选择至少一项要修改的限额。');
      return;
    }
    if (
      window.confirm(
        `将修改“${group.name}”中 ${group.member_ids.length} 个 Key 的所选限额。确认应用？`,
      )
    ) {
      setError('');
      void onChange({ limits: patch });
    }
  };
  return (
    <fieldset className="key-group-editor" disabled={busy}>
      <legend>
        {group.name} · {group.member_ids.length} 个 Key
      </legend>
      {error && <p role="alert">{error}</p>}
      <form
        className="key-group-row"
        onSubmit={(event) => {
          event.preventDefault();
          void onChange({ name: name.trim() });
        }}
      >
        <label className="form-field">
          分组名称
          <input
            maxLength={128}
            required
            value={name}
            onChange={(event) => setName(event.target.value)}
          />
        </label>
        <button className="button button--secondary" type="submit">
          重命名
        </button>
        <button
          className="text-button"
          type="button"
          onClick={() => {
            if (window.confirm(`删除分组“${group.name}”？`)) void onChange({ delete: true });
          }}
        >
          删除分组
        </button>
      </form>
      <h3>分组成员</h3>
      <div className="key-group-members">
        {keys.map((key) => (
          <label key={key.id}>
            <input
              type="checkbox"
              checked={members.includes(key.id)}
              disabled={busy || occupied.has(key.id)}
              onChange={(event) =>
                setMembers((current) =>
                  event.target.checked
                    ? [...current, key.id]
                    : current.filter((id) => id !== key.id),
                )
              }
            />
            {key.name}
            {occupied.has(key.id) ? '（其他分组）' : ''}
          </label>
        ))}
        {!keys.length && <p>请先创建 API Key。</p>}
      </div>
      <button
        className="button button--secondary"
        type="button"
        onClick={() => void onChange({ member_ids: members })}
      >
        保存成员
      </button>
      <h3>批量修改限额</h3>
      <p>按成员分别设置限额。</p>
      <div className="key-group-limits">
        {fields.map(([field, label]) => {
          const input = limits[field] ?? { action: 'keep', value: '' };
          return (
            <div className="form-field" key={field}>
              <label htmlFor={`group-${field}`}>{label}</label>
              <select
                id={`group-${field}`}
                value={input.action}
                onChange={(event) =>
                  setLimits((current) => ({
                    ...current,
                    [field]: { ...input, action: event.target.value as LimitAction['action'] },
                  }))
                }
              >
                <option value="keep">保持不变</option>
                <option value="set">设为</option>
                <option value="clear">取消限制</option>
              </select>
              {input.action === 'set' && (
                <input
                  aria-label={`${label}数值`}
                  type="number"
                  min="1"
                  step="1"
                  value={input.value}
                  onChange={(event) =>
                    setLimits((current) => ({
                      ...current,
                      [field]: { ...input, value: event.target.value },
                    }))
                  }
                />
              )}
            </div>
          );
        })}
      </div>
      <button
        className="button button--primary"
        type="button"
        disabled={busy || group.member_ids.length === 0}
        onClick={applyLimits}
      >
        应用到已保存成员
      </button>
    </fieldset>
  );
}

export default function APIKeyGroups({
  keys,
  onChanged,
}: {
  keys: APIKeyResource[];
  onChanged: () => Promise<void>;
}) {
  const [open, setOpen] = useState(false);
  const [groups, setGroups] = useState<APIKeyGroup[]>([]);
  const [selected, setSelected] = useState('');
  const [name, setName] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [loaded, setLoaded] = useState(false);
  const [dirty, setDirty] = useState(false);
  const reload = async (signal?: AbortSignal) => {
    const next = await listAPIKeyGroups(signal ? withSignal(signal) : undefined);
    if (signal?.aborted) return;
    setGroups(next);
    setLoaded(true);
    setSelected((id) => (next.some((item) => item.id === id) ? id : (next[0]?.id ?? '')));
  };
  const run = async (action: () => Promise<unknown>, mutation = true) => {
    setBusy(true);
    setError('');
    setNotice('');
    try {
      await action();
      await reload();
      if (mutation) {
        await onChanged();
        setDirty(false);
        setNotice('分组操作已保存。');
      }
    } catch (cause) {
      setError(adminErrorMessage(cause));
      try {
        await reload();
        if (mutation) await onChanged();
      } catch {
        setLoaded(false);
      }
    } finally {
      setBusy(false);
    }
  };
  usePagePolling(
    async (signal) => {
      try {
        await reload(signal);
      } catch (e) {
        if (!signal.aborted) setError(adminErrorMessage(e));
      }
    },
    0,
    open,
    busy || dirty,
  );
  const group = groups.find((item) => item.id === selected);
  return (
    <section
      onChangeCapture={() => setDirty(true)}
      className="panel key-groups"
      aria-label="API Key 分组"
    >
      <div className="key-list__heading">
        <h2>分组管理</h2>
        <button
          className="text-button"
          type="button"
          disabled={busy}
          onClick={() => {
            setOpen(!open);
            setDirty(false);
          }}
        >
          {open ? '收起分组' : '管理分组'}
        </button>
      </div>
      {open && (
        <>
          {error && <p role="alert">{error}</p>}
          {notice && <p role="status">{notice}</p>}
          <form
            className="key-group-row"
            onSubmit={(event) => {
              event.preventDefault();
              void run(async () => {
                const created = await createAPIKeyGroup(name.trim());
                setSelected(created.id);
                setName('');
              });
            }}
          >
            <label className="form-field">
              新分组名称
              <input
                required
                maxLength={128}
                value={name}
                disabled={busy || !loaded}
                onChange={(event) => setName(event.target.value)}
              />
            </label>
            <button className="button button--secondary" disabled={busy || !loaded} type="submit">
              创建分组
            </button>
            <button
              className="text-button"
              type="button"
              disabled={busy}
              onClick={() => void run(async () => {}, false)}
            >
              刷新分组
            </button>
          </form>
          {loaded && (
            <label className="form-field">
              选择分组
              <select
                value={selected}
                disabled={busy}
                onChange={(event) => {
                  setSelected(event.target.value);
                  setError('');
                  setNotice('');
                }}
              >
                <option value="">请选择分组</option>
                {groups.map((item) => (
                  <option key={item.id} value={item.id}>
                    {item.name}（{item.member_ids.length}）
                  </option>
                ))}
              </select>
            </label>
          )}
          {group && loaded && (
            <GroupEditor
              key={`${group.id}:${group.revision}:${keys.map((key) => key.id).join(',')}`}
              group={group}
              groups={groups}
              keys={keys}
              busy={busy}
              onChange={(change) => run(() => updateAPIKeyGroup(group, change))}
            />
          )}
        </>
      )}
    </section>
  );
}
