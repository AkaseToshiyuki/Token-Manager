import { usePagePolling, withSignal } from './pagePolling';
import {
  AlertTriangle,
  Check,
  CircleGauge,
  KeyRound,
  Pencil,
  Plus,
  RefreshCw,
  Server,
  ShieldCheck,
  Trash2,
  X,
  Zap,
} from 'lucide-react';
import { type FormEvent, useCallback, useEffect, useMemo, useState } from 'react';
import {
  AdminApiError,
  type BackendCredentialType,
  type BackendProvider,
  type BackendResource,
  type BackendTestResult,
  adminErrorMessage,
  archiveBackend,
  createBackend,
  listBackends,
  patchBackend,
  probeBackend,
  testBackend,
} from './adminApi';

type CredentialChoice = BackendCredentialType | 'preserve';

interface BackendFormState {
  name: string;
  baseURL: string;
  provider: BackendProvider;
  enabled: boolean;
  credential: CredentialChoice;
  secret: string;
}

const emptyForm: BackendFormState = {
  name: '',
  baseURL: 'http://localhost:8000',
  provider: 'auto',
  enabled: true,
  credential: 'none',
  secret: '',
};

const providerLabels: Record<BackendProvider | '', string> = {
  '': '尚未识别',
  auto: '自动识别',
  llama_cpp: 'llama.cpp',
  vllm: 'vLLM',
  sglang: 'SGLang',
  lmstudio: 'LM Studio',
  ollama: 'Ollama',
  generic_openai: 'OpenAI-compatible',
};

const healthLabels: Record<BackendResource['health']['state'], string> = {
  unknown: '等待探测',
  healthy: '健康',
  degraded: '性能下降',
  unhealthy: '不可用',
  disabled: '已停用',
};

function credentialInput(form: BackendFormState) {
  if (form.credential === 'preserve') return undefined;
  if (form.credential === 'bearer') return { type: 'bearer' as const, secret: form.secret };
  return { type: 'none' as const };
}

function formatProbeTime(value: number | null): string {
  if (value === null) return '尚未探测';
  const milliseconds = value < 1_000_000_000_000 ? value * 1000 : value;
  return new Intl.DateTimeFormat('zh-CN', {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
  }).format(new Date(milliseconds));
}

function BackendSummary({ items, ready }: { items: BackendResource[]; ready: boolean }) {
  const healthy = items.filter((item) => item.enabled && item.health.state === 'healthy').length;
  const enabled = items.filter((item) => item.enabled).length;
  const models = items.reduce((total, item) => total + item.model_summary.available, 0);
  const attention = items.filter(
    (item) =>
      item.enabled && (item.health.state === 'unhealthy' || item.health.state === 'degraded'),
  ).length;
  return (
    <section className="backend-summary" aria-label="后端概况">
      <article>
        <Server size={18} />
        <span>
          已登记<strong>{ready ? items.length : '—'}</strong>
          {ready && <small>{enabled} 个已启用</small>}
        </span>
      </article>
      <article>
        <ShieldCheck size={18} />
        <span>
          健康后端<strong>{ready ? healthy : '—'}</strong>
        </span>
      </article>
      <article>
        <Zap size={18} />
        <span>
          可用模型<strong>{ready ? models : '—'}</strong>
        </span>
      </article>
      <article className={attention ? 'backend-summary__attention' : ''}>
        <AlertTriangle size={18} />
        <span>
          需要关注<strong>{ready ? attention : '—'}</strong>
        </span>
      </article>
    </section>
  );
}

function BackendForm({
  editing,
  onCancel,
  onConflict,
  onSaved,
}: {
  editing: BackendResource | null;
  onCancel: () => void;
  onConflict: (message: string) => Promise<void>;
  onSaved: (backend: BackendResource) => void;
}) {
  const [form, setForm] = useState<BackendFormState>(emptyForm);
  const [error, setError] = useState('');
  const [testing, setTesting] = useState(false);
  const [saving, setSaving] = useState(false);
  const [testResult, setTestResult] = useState<BackendTestResult | null>(null);

  useEffect(() => {
    setError('');
    setTestResult(null);
    setForm(
      editing
        ? {
            name: editing.name,
            baseURL: editing.base_url,
            provider: editing.configured_provider,
            enabled: editing.enabled,
            credential: 'preserve',
            secret: '',
          }
        : emptyForm,
    );
  }, [editing]);

  const set = <K extends keyof BackendFormState>(key: K, value: BackendFormState[K]) => {
    setForm((current) => ({ ...current, [key]: value }));
    setTestResult(null);
  };

  const validate = () => {
    if (!form.name.trim()) return '请输入后端名称。';
    if (!form.baseURL.trim()) return '请输入后端 API 地址。';
    if (form.credential === 'bearer' && !form.secret) return '请输入 Bearer Token。';
    return '';
  };

  const runTest = async () => {
    const message = validate();
    if (message) {
      setError(message);
      return;
    }
    if (form.credential === 'preserve') {
      setError('测试连接前，请输入 Bearer Token 或选择无鉴权。');
      return;
    }
    setError('');
    setTesting(true);
    try {
      const result = await testBackend({
        name: form.name.trim(),
        base_url: form.baseURL.trim(),
        provider: form.provider,
        credential: credentialInput(form)!,
      });
      setTestResult(result);
    } catch (cause) {
      setError(adminErrorMessage(cause));
    } finally {
      setForm((current) => ({ ...current, secret: '' }));
      setTesting(false);
    }
  };

  const submit = async (event: FormEvent) => {
    event.preventDefault();
    const message = validate();
    if (message) {
      setError(message);
      return;
    }
    setError('');
    setSaving(true);
    try {
      const credential = credentialInput(form);
      const backend = editing
        ? await patchBackend(editing.id, {
            revision: editing.revision,
            name: form.name.trim(),
            base_url: form.baseURL.trim(),
            provider: form.provider,
            enabled: form.enabled,
            ...(credential ? { credential } : {}),
          })
        : await createBackend({
            name: form.name.trim(),
            base_url: form.baseURL.trim(),
            provider: form.provider,
            enabled: form.enabled,
            credential: credential!,
          });
      setForm(emptyForm);
      setTestResult(null);
      onSaved(backend);
    } catch (cause) {
      if (cause instanceof AdminApiError && cause.code === 'revision_conflict') {
        await onConflict(adminErrorMessage(cause));
        return;
      }
      setError(adminErrorMessage(cause));
    } finally {
      setForm((current) => ({ ...current, secret: '' }));
      setSaving(false);
    }
  };

  return (
    <section className="panel backend-editor" aria-labelledby="backend-editor-title">
      <div className="panel__heading">
        <div>
          <h2 id="backend-editor-title">{editing ? `编辑 ${editing.name}` : '登记推理后端'}</h2>
        </div>
        <button
          className="icon-button backend-editor__close"
          type="button"
          onClick={onCancel}
          aria-label="关闭后端表单"
        >
          <X size={18} />
        </button>
      </div>
      {error && (
        <div className="form-alert" role="alert">
          <AlertTriangle size={17} />
          <span>{error}</span>
        </div>
      )}
      {testResult && (
        <div className="backend-test-result" role="status">
          <Check size={18} />
          <span>
            <strong>连接测试通过</strong>
            <small>
              {providerLabels[testResult.effective_provider]} · {testResult.model_count} 个模型 ·{' '}
              {testResult.latency_ms} ms
            </small>
          </span>
        </div>
      )}
      <form className="backend-form" onSubmit={(event) => void submit(event)} noValidate>
        <div className="form-row">
          <div className="form-field">
            <label htmlFor="backend-name">名称</label>
            <input
              id="backend-name"
              value={form.name}
              onChange={(event) => set('name', event.target.value)}
              disabled={saving || testing}
              placeholder="例如：本机 vLLM"
              required
            />
          </div>
          <div className="form-field">
            <label htmlFor="backend-provider">服务类型</label>
            <select
              id="backend-provider"
              value={form.provider}
              onChange={(event) => set('provider', event.target.value as BackendProvider)}
              disabled={saving || testing}
            >
              <option value="auto">自动识别</option>
              <option value="vllm">vLLM</option>
              <option value="sglang">SGLang</option>
              <option value="lmstudio">LM Studio</option>
              <option value="ollama">Ollama</option>
              <option value="llama_cpp">llama.cpp</option>
              <option value="generic_openai">通用 OpenAI-compatible（含 Ollama、LM Studio）</option>
            </select>
          </div>
        </div>
        <div className="form-field">
          <label htmlFor="backend-url">API 地址</label>
          <input
            id="backend-url"
            type="url"
            value={form.baseURL}
            onChange={(event) => set('baseURL', event.target.value)}
            disabled={saving || testing}
            placeholder="http://localhost:8000"
            required
          />
          <small>填写服务根地址或 /v1 地址。</small>
        </div>
        <div className="form-row">
          <div className="form-field">
            <label htmlFor="backend-credential">上游鉴权</label>
            <select
              id="backend-credential"
              value={form.credential}
              onChange={(event) => set('credential', event.target.value as CredentialChoice)}
              disabled={saving || testing}
            >
              {editing && <option value="preserve">保留现有凭据</option>}
              <option value="none">无鉴权</option>
              <option value="bearer">Bearer Token</option>
            </select>
          </div>
          <div className="form-field">
            <label htmlFor="backend-secret">Bearer Token</label>
            <input
              id="backend-secret"
              type="password"
              autoComplete="new-password"
              value={form.secret}
              onChange={(event) => set('secret', event.target.value)}
              disabled={saving || testing || form.credential !== 'bearer'}
            />
            <small>{editing?.credential.configured ? '更换服务地址时请重新填写凭据。' : ''}</small>
          </div>
        </div>
        <label className="backend-toggle">
          <input
            type="checkbox"
            checked={form.enabled}
            onChange={(event) => set('enabled', event.target.checked)}
            disabled={saving || testing}
          />
          <span>
            <strong>{editing ? '启用此后端' : '创建后启用'}</strong>
            <small>启用时测试连接。</small>
          </span>
        </label>
        <div className="backend-form__actions">
          <button
            className="button button--secondary"
            type="button"
            onClick={() => void runTest()}
            disabled={saving || testing}
          >
            <CircleGauge size={16} />
            {testing ? '测试中…' : '测试连接'}
          </button>
          <button className="button button--primary" type="submit" disabled={saving || testing}>
            {saving ? '保存中…' : editing ? '保存更改' : '登记后端'}
          </button>
        </div>
      </form>
    </section>
  );
}

function BackendCard({
  backend,
  busy,
  onEdit,
  onToggle,
  onProbe,
  onArchive,
}: {
  backend: BackendResource;
  busy: boolean;
  onEdit: () => void;
  onToggle: () => void;
  onProbe: () => void;
  onArchive: () => void;
}) {
  const provider = backend.effective_provider || backend.configured_provider;
  return (
    <article className="panel backend-card">
      <div className="backend-card__top">
        <span className={`backend-health backend-health--${backend.health.state}`}>
          <i />
          {healthLabels[backend.health.state]}
        </span>
        <span className="backend-card__provider">{providerLabels[provider]}</span>
      </div>
      <div className="backend-card__identity">
        <span className="backend-card__icon">
          <Server size={20} />
        </span>
        <span>
          <h3>{backend.name}</h3>
          <code>{backend.base_url}</code>
        </span>
      </div>
      <dl className="backend-card__metrics">
        <div>
          <dt>可用模型</dt>
          <dd>{backend.model_summary.available}</dd>
        </div>
        <div>
          <dt>最近延迟</dt>
          <dd>
            {backend.health.last_latency_ms === null ? '—' : `${backend.health.last_latency_ms} ms`}
          </dd>
        </div>
        <div>
          <dt>熔断器</dt>
          <dd>
            {backend.health.circuit === 'closed'
              ? '关闭'
              : backend.health.circuit === 'open'
                ? '开启'
                : '半开'}
          </dd>
        </div>
      </dl>
      <div className="backend-card__meta">
        <span>
          <KeyRound size={13} />
          {backend.credential.configured ? 'Bearer 已配置' : '无上游凭据'}
        </span>
        <span>探测：{formatProbeTime(backend.health.last_probe_at)}</span>
      </div>
      {backend.health.last_reason_code && backend.health.state !== 'healthy' && (
        <p className="backend-card__reason">状态代码：{backend.health.last_reason_code}</p>
      )}
      <div className="backend-card__actions">
        <button
          className="button button--secondary"
          type="button"
          onClick={onProbe}
          disabled={busy || !backend.enabled}
        >
          <RefreshCw className={busy ? 'spin' : ''} size={15} />
          立即探测
        </button>
        <button className="button button--secondary" type="button" onClick={onEdit} disabled={busy}>
          <Pencil size={15} />
          编辑
        </button>
        <button
          className="button button--secondary"
          type="button"
          onClick={onToggle}
          disabled={busy}
        >
          {backend.enabled ? '停用' : '启用'}
        </button>
        <button
          className="icon-button backend-card__archive"
          type="button"
          onClick={onArchive}
          disabled={busy}
          aria-label={`归档 ${backend.name}`}
        >
          <Trash2 size={16} />
        </button>
      </div>
    </article>
  );
}

export default function BackendsPage() {
  const [items, setItems] = useState<BackendResource[]>([]);
  const [loading, setLoading] = useState(true);
  const [ready, setReady] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [editorOpen, setEditorOpen] = useState(false);
  const [editing, setEditing] = useState<BackendResource | null>(null);
  const [busyID, setBusyID] = useState<string | null>(null);

  const load = useCallback(async (signal?: AbortSignal, background = false): Promise<boolean> => {
    if (!background) {
      setLoading(true);
      setError('');
    }
    try {
      const items = await listBackends(signal ? withSignal(signal) : undefined);
      if (signal?.aborted) return false;
      setItems(items);
      setReady(true);
      return true;
    } catch (cause) {
      if (signal?.aborted) return false;
      setError(adminErrorMessage(cause));
      if (!background) setReady(false);
      return false;
    } finally {
      setLoading(false);
    }
  }, []);

  const refreshPage = usePagePolling(load, 0, true, Boolean(busyID));
  const sorted = useMemo(
    () => [...items].sort((left, right) => left.name.localeCompare(right.name, 'zh-CN')),
    [items],
  );
  const replace = (backend: BackendResource) =>
    setItems((current) => current.map((item) => (item.id === backend.id ? backend : item)));

  const mutate = async (backend: BackendResource, operation: 'probe' | 'toggle' | 'archive') => {
    if (operation === 'archive' && !window.confirm(`归档“${backend.name}”并停止监测？`)) return;
    setBusyID(backend.id);
    setError('');
    setNotice('');
    try {
      if (operation === 'probe') {
        replace(await probeBackend(backend.id, backend.revision));
        setNotice(`“${backend.name}”探测完成。`);
      } else if (operation === 'toggle') {
        replace(
          await patchBackend(backend.id, { revision: backend.revision, enabled: !backend.enabled }),
        );
        setNotice(`“${backend.name}”已${backend.enabled ? '停用' : '启用'}。`);
      } else {
        await archiveBackend(backend.id, backend.revision);
        setItems((current) => current.filter((item) => item.id !== backend.id));
        setNotice(`“${backend.name}”已归档。`);
      }
    } catch (cause) {
      setError(adminErrorMessage(cause));
      if (cause instanceof AdminApiError && cause.code === 'revision_conflict') {
        const message = adminErrorMessage(cause);
        if (await load()) setError(message);
      }
    } finally {
      setBusyID(null);
    }
  };

  return (
    <div className="page backend-page">
      <section className="backend-heading">
        <div>
          <h2>推理后端</h2>
        </div>
        <button
          className="button button--primary"
          type="button"
          onClick={() => {
            setEditing(null);
            setEditorOpen(true);
          }}
        >
          <Plus size={17} />
          添加后端
        </button>
      </section>
      {error && (
        <div className="backend-feedback backend-feedback--error" role="alert">
          <AlertTriangle size={17} />
          <span>{error}</span>
          <button type="button" onClick={() => setError('')} aria-label="关闭错误提示">
            <X size={15} />
          </button>
        </div>
      )}
      {notice && (
        <div className="backend-feedback backend-feedback--success" role="status">
          <Check size={17} />
          <span>{notice}</span>
          <button type="button" onClick={() => setNotice('')} aria-label="关闭成功提示">
            <X size={15} />
          </button>
        </div>
      )}
      <BackendSummary items={items} ready={ready && !loading} />
      {editorOpen && (
        <BackendForm
          editing={editing}
          onCancel={() => {
            setEditorOpen(false);
            setEditing(null);
          }}
          onConflict={async (message) => {
            setEditorOpen(false);
            setEditing(null);
            if (await load()) setError(`${message} 目录已刷新，请重新编辑。`);
          }}
          onSaved={(backend) => {
            setItems((current) =>
              editing
                ? current.map((item) => (item.id === backend.id ? backend : item))
                : [...current, backend],
            );
            setNotice(`“${backend.name}”已保存。`);
            setEditorOpen(false);
            setEditing(null);
          }}
        />
      )}
      <section className="backend-list" aria-busy={loading} aria-label="后端服务列表">
        <div className="backend-list__heading">
          <div>
            <h2>全部后端</h2>
          </div>
          <button
            className="button button--secondary"
            type="button"
            onClick={refreshPage}
            disabled={loading}
          >
            <RefreshCw className={loading ? 'spin' : ''} size={15} />
            刷新
          </button>
        </div>
        {loading ? (
          <div className="backend-loading" role="status">
            <RefreshCw className="spin" size={22} />
            正在读取后端目录…
          </div>
        ) : !ready ? null : sorted.length === 0 ? (
          <div className="panel backend-empty">
            <span>
              <Server size={25} />
            </span>
            <h3>尚未登记推理后端</h3>
            <button
              className="button button--primary"
              type="button"
              onClick={() => setEditorOpen(true)}
            >
              <Plus size={16} />
              登记第一个后端
            </button>
          </div>
        ) : (
          <div className="backend-grid">
            {sorted.map((backend) => (
              <BackendCard
                key={backend.id}
                backend={backend}
                busy={busyID === backend.id}
                onEdit={() => {
                  setEditing(backend);
                  setEditorOpen(true);
                }}
                onProbe={() => void mutate(backend, 'probe')}
                onToggle={() => void mutate(backend, 'toggle')}
                onArchive={() => void mutate(backend, 'archive')}
              />
            ))}
          </div>
        )}
      </section>
    </div>
  );
}
