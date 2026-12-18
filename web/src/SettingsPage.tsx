import KeyPrefixEditor from './KeyPrefixEditor';
import { usePagePolling, withSignal } from './pagePolling';
import RetentionEditor from './RetentionEditor';
import { useState, type FormEvent } from 'react';
import {
  AdminApiError,
  adminErrorMessage,
  getInferenceListeners,
  schedulerSettings,
  type SchedulerSettings,
  type InferenceListeners,
} from './adminApi';

export default function SettingsPage() {
  const [settings, setSettings] = useState<SchedulerSettings | null>(null);
  const [ports, setPorts] = useState<InferenceListeners | null>(null);
  const [error, setError] = useState(''),
    [portError, setPortError] = useState(''),
    [notice, setNotice] = useState('');
  const [saving, setSaving] = useState(false),
    [reload, setReload] = useState(0);
  const [saved, setSaved] = useState<SchedulerSettings | null>(null);
  const dirty = settings !== saved;
  function restore(value: SchedulerSettings | null) {
    setSettings(value);
    setSaved(value);
    setError('');
    setNotice('');
  }
  usePagePolling(
    async (signal) => {
      const [config, listeners] = await Promise.allSettled([
        schedulerSettings(undefined, withSignal(signal)),
        getInferenceListeners(withSignal(signal)),
      ]);
      if (signal.aborted) return;
      if (config.status === 'fulfilled') {
        setSettings(config.value);
        setSaved(config.value);
        setError('');
      } else setError(adminErrorMessage(config.reason));
      if (listeners.status === 'fulfilled') {
        setPorts(listeners.value);
        setPortError('');
      } else setPortError(adminErrorMessage(listeners.reason));
    },
    reload,
    true,
    saving || dirty,
  );
  async function save(event: FormEvent) {
    event.preventDefault();
    if (!settings || !dirty || saving) return;
    setSaving(true);
    setError('');
    setNotice('');
    try {
      restore(await schedulerSettings(settings));
      setNotice('已保存');
    } catch (e) {
      setError(adminErrorMessage(e));
      if (e instanceof AdminApiError && e.code === 'revision_conflict') {
        try {
          setSaved(await schedulerSettings());
          setError('配置已变更，请重新载入');
        } catch (err) {
          setError(adminErrorMessage(err));
        }
      }
    } finally {
      setSaving(false);
    }
  }
  function changePolicy(patch: Partial<SchedulerSettings['queue_policy']>) {
    setSettings(
      (current) => current && { ...current, queue_policy: { ...current.queue_policy, ...patch } },
    );
    setNotice('');
  }
  return (
    <div className="page settings-page">
      <section className="panel management-section queue-editor">
        <div className="panel__heading">
          <h2>调度队列</h2>
          {settings && (
            <span className="queue-mode">
              {dirty
                ? '未保存'
                : settings.queue_policy.queue_on_key_limit
                  ? '自动排队'
                  : '并发满时拒绝'}
            </span>
          )}
        </div>
        {error && (
          <div role="alert">
            {error}{' '}
            <button
              className="button button--secondary"
              onClick={() => {
                restore(saved);
                setReload((n) => n + 1);
              }}
            >
              刷新
            </button>
          </div>
        )}
        {settings ? (
          <form
            onChangeCapture={() => {
              setNotice('');
            }}
            className="settings-form queue-policy"
            onSubmit={save}
          >
            <label className="queue-toggle">
              <input
                type="checkbox"
                disabled={saving}
                checked={settings.queue_policy.queue_on_key_limit}
                onChange={(e) => changePolicy({ queue_on_key_limit: e.target.checked })}
              />
              Key 并发满时自动排队
            </label>
            <label className="queue-toggle">
              <input
                type="checkbox"
                disabled={saving}
                checked={settings.queue_policy.show_eta}
                onChange={(e) => changePolicy({ show_eta: e.target.checked })}
              />
              显示预计开始时间
            </label>
            <label className="form-field">
              最大等待请求数
              <input
                type="number"
                min="1"
                max="4096"
                required
                disabled={saving}
                value={settings.max_queued || ''}
                onChange={(e) => setSettings({ ...settings, max_queued: Number(e.target.value) })}
              />
            </label>
            <label className="form-field">
              队列 Token 估算上限
              <input
                type="number"
                min="1"
                max="1048576"
                required
                disabled={saving}
                value={settings.max_queue_work || ''}
                onChange={(e) =>
                  setSettings({ ...settings, max_queue_work: Number(e.target.value) })
                }
              />
            </label>
            {(
              [
                ['max_per_key', '每个 Key 最多排队数', 4096],
                ['timeout_seconds', '最长等待（秒）', 7200],
                ['update_seconds', '状态更新间隔（秒）', 60],
                ['heartbeat_seconds', '保活间隔（秒）', 60],
              ] as const
            ).map(([field, label, max]) => (
              <label className="form-field" key={field}>
                {label}
                <input
                  type="number"
                  min={1}
                  max={max}
                  required
                  disabled={saving}
                  value={settings.queue_policy[field] || ''}
                  onChange={(e) => changePolicy({ [field]: Number(e.target.value) })}
                />
              </label>
            ))}
            <div className="settings-actions">
              <button
                type="submit"
                className="button button--primary"
                disabled={saving || !dirty || settings.revision !== saved?.revision}
              >
                {saving ? '保存中…' : '保存'}
              </button>{' '}
              {dirty && (
                <button
                  className="button button--secondary"
                  type="button"
                  disabled={saving}
                  onClick={() => restore(saved)}
                >
                  取消
                </button>
              )}
              <span role="status">{notice}</span>
            </div>
          </form>
        ) : (
          !error && <p role="status">正在读取…</p>
        )}
      </section>
      <div className="settings-aside">
        {' '}
        <KeyPrefixEditor />
        <section className="panel management-section">
          <div className="panel__heading">
            <h2>推理端口</h2>
          </div>
          {portError ? (
            <p role="alert">{portError}</p>
          ) : ports ? (
            <dl className="settings-ports">
              {(['openai', 'claude'] as const).map((name) => (
                <div key={name}>
                  <dt>{name === 'openai' ? 'OpenAI' : 'Claude'}</dt>
                  <dd>{ports[name]?.port ?? '未启用'}</dd>
                </div>
              ))}
            </dl>
          ) : (
            <p role="status">正在读取…</p>
          )}
        </section>
        <RetentionEditor />
      </div>
    </div>
  );
}
