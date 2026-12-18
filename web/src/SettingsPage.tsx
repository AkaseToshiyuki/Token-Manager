import KeyPrefixEditor from './KeyPrefixEditor';
import { usePagePolling, withSignal } from './pagePolling';
import RetentionEditor from './RetentionEditor';
import { useRef, useState, type FormEvent } from 'react';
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
  const dirty = useRef(false);
  usePagePolling(
    async (signal) => {
      const [config, listeners] = await Promise.allSettled([
        schedulerSettings(undefined, withSignal(signal)),
        getInferenceListeners(withSignal(signal)),
      ]);
      if (signal.aborted) return;
      if (config.status === 'fulfilled') {
        if (!dirty.current) setSettings(config.value);
      } else setError(adminErrorMessage(config.reason));
      if (listeners.status === 'fulfilled') {
        setPorts(listeners.value);
        setPortError('');
      } else setPortError(adminErrorMessage(listeners.reason));
    },
    reload,
    true,
    saving,
  );
  async function save(event: FormEvent) {
    event.preventDefault();
    if (!settings) return;
    setSaving(true);
    setError('');
    setNotice('');
    try {
      setSettings(await schedulerSettings(settings));
      dirty.current = false;
      setNotice('已保存');
    } catch (e) {
      setError(adminErrorMessage(e));
      if (e instanceof AdminApiError && e.code === 'revision_conflict') {
        try {
          setSettings(await schedulerSettings());
          dirty.current = false;
        } catch (err) {
          setError(adminErrorMessage(err));
        }
      }
    } finally {
      setSaving(false);
    }
  }
  return (
    <div className="page settings-page">
      <KeyPrefixEditor />
      <RetentionEditor />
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
      <section className="panel management-section">
        <div className="panel__heading">
          <h2>调度队列</h2>
        </div>
        {error && (
          <div role="alert">
            {error}{' '}
            <button className="button button--secondary" onClick={() => setReload((n) => n + 1)}>
              刷新
            </button>
          </div>
        )}
        {settings ? (
          <form
            onChangeCapture={() => {
              dirty.current = true;
            }}
            className="settings-form"
            onSubmit={save}
          >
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
            <div>
              <button type="submit" className="button button--primary" disabled={saving}>
                保存
              </button>{' '}
              <span role="status">{notice}</span>
            </div>
          </form>
        ) : (
          !error && <p role="status">正在读取…</p>
        )}
      </section>
    </div>
  );
}
