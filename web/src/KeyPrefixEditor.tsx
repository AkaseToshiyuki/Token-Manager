import { useState, type FormEvent } from 'react';
import {
  keyPrefixSettings,
  type PrefixSettings,
  adminErrorMessage,
  AdminApiError,
} from './adminApi';
import { usePagePolling, withSignal } from './pagePolling';

export default function KeyPrefixEditor() {
  const [saved, setSaved] = useState<PrefixSettings | null>(null);
  const [draft, setDraft] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const value = draft ?? saved?.prefix ?? '';
  const valid = /^[A-Za-z0-9_]{1,32}$/.test(value);
  usePagePolling(
    async (signal) => {
      try {
        const next = await keyPrefixSettings(undefined, withSignal(signal));
        if (!signal.aborted) {
          setSaved(next);
          setError('');
        }
      } catch (e) {
        if (!signal.aborted) setError(adminErrorMessage(e));
      }
    },
    0,
    true,
    saving || draft !== null,
  );
  async function save(e: FormEvent) {
    e.preventDefault();
    if (!saved || !valid || saving) return;
    setSaving(true);
    setError('');
    try {
      setSaved(await keyPrefixSettings({ ...saved, prefix: value }));
      setDraft(null);
      setNotice('已保存');
    } catch (e) {
      setError(adminErrorMessage(e));
      if (e instanceof AdminApiError && e.code === 'revision_conflict') {
        try {
          setSaved(await keyPrefixSettings());
        } catch (err) {
          setError(adminErrorMessage(err));
        }
      }
    } finally {
      setSaving(false);
    }
  }
  return (
    <section className="panel management-section">
      <div className="panel__heading">
        <h2>API 密钥前缀</h2>
      </div>
      <form className="settings-form" onSubmit={save}>
        <label className="form-field">
          新建与轮换
          <input
            required
            maxLength={32}
            autoComplete="off"
            spellCheck={false}
            disabled={!saved || saving}
            value={value}
            onChange={(e) => {
              setDraft(e.target.value);
              setError('');
              setNotice('');
            }}
            aria-invalid={!!saved && !valid}
          />
        </label>
        {saved && !valid && <span role="alert">请输入 1–32 位字母、数字或下划线</span>}
        {error && <span role="alert">{error}</span>}
        <div>
          <button
            type="submit"
            className="button button--primary"
            disabled={!saved || !valid || saving || value === saved.prefix}
          >
            保存前缀
          </button>{' '}
          {draft !== null && (
            <button
              type="button"
              className="button button--secondary"
              disabled={saving}
              onClick={() => {
                setDraft(null);
                setError('');
              }}
            >
              取消
            </button>
          )}
          <span role="status">{notice}</span>
        </div>
      </form>
    </section>
  );
}
