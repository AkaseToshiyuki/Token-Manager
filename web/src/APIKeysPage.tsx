import { usePagePolling, withSignal } from './pagePolling';
import { type KeyActivity } from './adminApi';
import {
  AlertTriangle,
  Check,
  Clipboard,
  Eye,
  KeyRound,
  Pencil,
  Plus,
  RefreshCw,
  RotateCw,
  ShieldCheck,
  Trash2,
  X,
} from 'lucide-react';
import {
  type FormEvent,
  type ReactNode,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from 'react';
import InferenceAddresses from './InferenceAddresses';
import APIKeyGroups from './APIKeyGroups';
import {
  AdminApiError,
  type APIKeyInput,
  type APIKeyLimits,
  type APIKeyResource,
  type APIKeyScope,
  type InferenceListeners,
  type LogicalModelResource,
  adminErrorMessage,
  createAPIKey,
  getKeyActivity,
  getInferenceListeners,
  listAPIKeys,
  listLogicalModels,
  listRevokedAPIKeys,
  patchAPIKey,
  purgeAPIKey,
  setKeyPaused,
  revealAPIKey,
  revokeAPIKey,
  rotateAPIKey,
  type RevokedAPIKey,
} from './adminApi';

type KeyFormState = {
  name: string;
  priority: string;
  openai: boolean;
  claude: boolean;
  grants: string[];
  expiresAt: string;
  maxConcurrency: string;
  requestsPerMinute: string;
  tokensPerMinute: string;
  dailyTokenLimit: string;
  monthlyTokenLimit: string;
};

const emptyForm: KeyFormState = {
  name: '',
  priority: '5',
  openai: true,
  claude: false,
  grants: [],
  expiresAt: '',
  maxConcurrency: '',
  requestsPerMinute: '',
  tokensPerMinute: '',
  dailyTokenLimit: '',
  monthlyTokenLimit: '',
};

const limitFields = [
  ['maxConcurrency', '最大并发', '例如 4'],
  ['requestsPerMinute', '每分钟请求', '例如 60'],
  ['tokensPerMinute', '每分钟 Token', '例如 100000'],
  ['dailyTokenLimit', '每日 Token', '留空不限'],
  ['monthlyTokenLimit', '每月 Token', '留空不限'],
] as const;

function integerOrNull(value: string): number | null {
  if (!value.trim()) return null;
  const parsed = Number(value);
  return Number.isSafeInteger(parsed) && parsed > 0 ? parsed : Number.NaN;
}

function dateTimeInput(value: number | string | null): string {
  if (value === null) return '';
  if (typeof value === 'string' || value > 253_402_300_799_999) return String(value);
  const date = new Date(value);
  const offset = date.getTimezoneOffset() * 60_000;
  return new Date(value - offset).toISOString().slice(0, 16);
}

function formFor(resource: APIKeyResource | null): KeyFormState {
  if (!resource) return emptyForm;
  return {
    name: resource.name,
    priority: String(resource.priority),
    openai: resource.scopes.includes('openai'),
    claude: resource.scopes.includes('claude'),
    grants: resource.model_grants,
    expiresAt: dateTimeInput(resource.expires_at),
    maxConcurrency: resource.limits.max_concurrency?.toString() ?? '',
    requestsPerMinute: resource.limits.requests_per_minute?.toString() ?? '',
    tokensPerMinute: resource.limits.tokens_per_minute?.toString() ?? '',
    dailyTokenLimit: resource.limits.daily_token_limit?.toString() ?? '',
    monthlyTokenLimit: resource.limits.monthly_token_limit?.toString() ?? '',
  };
}

function inputFromForm(form: KeyFormState): { input?: APIKeyInput; error?: string } {
  const priority = Number(form.priority);
  if (!form.name.trim()) return { error: '请输入 Key 名称。' };
  if (!form.priority.trim() || !Number.isInteger(priority) || priority < 0 || priority > 10) {
    return { error: '优先级必须是 0–10 的整数。' };
  }
  const scopes: APIKeyScope[] = [];
  if (form.openai) scopes.push('openai');
  if (form.claude) scopes.push('claude');
  if (scopes.length === 0) return { error: '至少选择一个 API 格式。' };
  const limitValues = limitFields.map(([field]) => integerOrNull(form[field]));
  if (limitValues.some((value) => Number.isNaN(value))) {
    return { error: '限额必须留空或输入 1–9007199254740991 的整数；历史超大值需先修正。' };
  }
  let expiresAt: number | null = null;
  if (form.expiresAt) {
    expiresAt = new Date(form.expiresAt).getTime();
    if (!Number.isSafeInteger(expiresAt) || expiresAt < 0 || expiresAt > 253_402_300_799_999)
      return { error: '过期时间无效；历史超范围日期需先修正。' };
  }
  const limits: APIKeyLimits = {
    max_concurrency: limitValues[0],
    requests_per_minute: limitValues[1],
    tokens_per_minute: limitValues[2],
    daily_token_limit: limitValues[3],
    monthly_token_limit: limitValues[4],
  };
  return {
    input: {
      name: form.name.trim(),
      priority,
      scopes,
      model_grants: form.grants,
      expires_at: expiresAt,
      limits,
    },
  };
}

function formatDate(value: number | string | null): string {
  if (value === null) return '永不过期';
  if (typeof value === 'string' || value > 253_402_300_799_999)
    return `超出日期范围（${value} ms）`;
  return new Intl.DateTimeFormat('zh-CN', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  }).format(new Date(value));
}

// max_concurrency 为 NULL 表示不限制（存储层合法值 ≥1，0 不可能入库）。
// 只读位必须显示「不限」而不是 0 或空串，防止误读为已配置上限 0。
function concurrencyText(value: number | string | null): string {
  return value === null ? '不限' : String(value);
}

function KeyEditor({
  editing,
  logicalModels,
  onCancel,
  onSaved,
  onIssued,
  onConflict,
}: {
  editing: APIKeyResource | null;
  logicalModels: LogicalModelResource[];
  onCancel: () => void;
  onSaved: (resource: APIKeyResource) => void;
  onIssued: (title: string, value: string, scopes: APIKeyScope[]) => void;
  onConflict: (message: string) => Promise<void>;
}) {
  const [form, setForm] = useState<KeyFormState>(() => formFor(editing));
  const [error, setError] = useState('');
  const [saving, setSaving] = useState(false);
  const unavailableGrants = useMemo(() => {
    const available = new Set(logicalModels.map((model) => model.id));
    return form.grants.filter((grant) => !available.has(grant));
  }, [form.grants, logicalModels]);

  useEffect(() => {
    setForm(formFor(editing));
    setError('');
  }, [editing]);

  const set = <K extends keyof KeyFormState>(field: K, value: KeyFormState[K]) => {
    setForm((current) => ({ ...current, [field]: value }));
  };

  const toggleGrant = (id: string, selected: boolean) => {
    setForm((current) => ({
      ...current,
      grants: selected
        ? [...new Set([...current.grants, id])].sort()
        : current.grants.filter((grant) => grant !== id),
    }));
  };

  const submit = async (event: FormEvent) => {
    event.preventDefault();
    if (unavailableGrants.length > 0) {
      setError('存在已归档或不可用的模型授权，请取消这些授权后再保存。');
      return;
    }
    const parsed = inputFromForm(form);
    if (!parsed.input) {
      setError(parsed.error ?? '请检查表单。');
      return;
    }
    setSaving(true);
    setError('');
    try {
      if (editing) {
        const resource = await patchAPIKey(editing.id, {
          revision: editing.revision,
          ...parsed.input,
          // The datetime-local field only displays minutes. Leave the stored milliseconds intact.
          expires_at:
            form.expiresAt === dateTimeInput(editing.expires_at)
              ? undefined
              : parsed.input.expires_at,
        });
        onSaved(resource);
      } else {
        const issued = await createAPIKey(parsed.input);
        onSaved(issued.resource);
        onIssued('新 API Key', issued.api_key, issued.resource.scopes);
      }
    } catch (cause) {
      if (cause instanceof AdminApiError && cause.code === 'revision_conflict') {
        await onConflict(adminErrorMessage(cause));
        return;
      }
      setError(adminErrorMessage(cause));
    } finally {
      setSaving(false);
    }
  };

  return (
    <section className="panel key-editor" aria-labelledby="key-editor-title">
      <div className="panel__heading">
        <div>
          <h2 id="key-editor-title">{editing ? `编辑 ${editing.name}` : '创建 API Key'}</h2>
        </div>
        <button
          className="icon-button"
          type="button"
          onClick={onCancel}
          aria-label="关闭 API Key 表单"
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
      <form className="key-form" onSubmit={(event) => void submit(event)} noValidate>
        <div className="form-row">
          <div className="form-field">
            <label htmlFor="key-name">名称</label>
            <input
              id="key-name"
              value={form.name}
              onChange={(event) => set('name', event.target.value)}
              placeholder="例如：团队 Agent"
              disabled={saving}
            />
          </div>
          <div className="form-field">
            <label htmlFor="key-priority">优先级 · 0 最高，10 最低</label>
            <input
              id="key-priority"
              type="number"
              required
              min="0"
              max="10"
              step="1"
              value={form.priority}
              onChange={(event) => set('priority', event.target.value)}
              disabled={saving}
            />
          </div>
        </div>
        <fieldset className="key-scope-field">
          <legend>API 格式权限</legend>
          <label>
            <input
              type="checkbox"
              checked={form.openai}
              onChange={(event) => set('openai', event.target.checked)}
              disabled={saving}
            />
            <span>
              <strong>OpenAI</strong>
              <small>Bearer 鉴权与 /v1 端点</small>
            </span>
          </label>
          <label>
            <input
              type="checkbox"
              checked={form.claude}
              onChange={(event) => set('claude', event.target.checked)}
              disabled={saving}
            />
            <span>
              <strong>Claude</strong>
              <small>x-api-key 与 Messages 端点</small>
            </span>
          </label>
        </fieldset>
        <fieldset className="key-model-field">
          <legend>逻辑模型权限</legend>
          {logicalModels.length === 0 && unavailableGrants.length === 0 ? (
            <div className="key-model-field__empty">尚无可授权的逻辑模型，请先建立模型路由池。</div>
          ) : (
            <div className="key-model-options">
              {logicalModels.map((model) => (
                <label key={model.id}>
                  <input
                    type="checkbox"
                    checked={form.grants.includes(model.id)}
                    onChange={(event) => toggleGrant(model.id, event.target.checked)}
                    disabled={saving}
                  />
                  <span>
                    <strong>{model.name}</strong>
                    <small>
                      {model.enabled ? '已启用' : '已停用'} · {model.targets.length} 个路由目标
                    </small>
                  </span>
                </label>
              ))}
              {unavailableGrants.map((id) => (
                <label className="key-model-option--unavailable" key={id}>
                  <input
                    type="checkbox"
                    checked
                    onChange={() => toggleGrant(id, false)}
                    disabled={saving}
                  />
                  <span>
                    <strong>不可用模型授权</strong>
                    <small>内部 ID {id} · 请取消后保存</small>
                  </span>
                </label>
              ))}
            </div>
          )}
        </fieldset>
        <div className="form-field">
          <label htmlFor="key-expiry">过期时间</label>
          <input
            id="key-expiry"
            type="datetime-local"
            value={form.expiresAt}
            onChange={(event) => set('expiresAt', event.target.value)}
            disabled={saving}
          />
          <small>留空表示长期有效。</small>
        </div>
        <div className="key-limit-grid">
          {limitFields.map(([field, label, placeholder]) => (
            <div className="form-field" key={field}>
              <label htmlFor={`key-${field}`}>{label}</label>
              <input
                id={`key-${field}`}
                type="number"
                min="1"
                step="1"
                value={form[field]}
                onChange={(event) => set(field, event.target.value)}
                placeholder={placeholder}
                disabled={saving}
              />
            </div>
          ))}
        </div>
        <div className="key-form__actions">
          <button className="button button--primary" type="submit" disabled={saving}>
            <ShieldCheck size={16} />
            {saving ? '正在保存…' : editing ? '保存策略' : '创建并显示 Key'}
          </button>
          <button
            className="button button--secondary"
            type="button"
            onClick={onCancel}
            disabled={saving}
          >
            取消
          </button>
        </div>
      </form>
    </section>
  );
}

export function SecretDialog({
  children,
  title,
  value,
  expiresAt,
  onClose,
}: {
  title: string;
  value: string;
  expiresAt: number;
  children?: ReactNode;
  onClose: () => void;
}) {
  const [copied, setCopied] = useState(false);

  useEffect(() => {
    const timeout = window.setTimeout(onClose, Math.max(0, expiresAt - Date.now()));
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key === 'Escape') onClose();
    };
    window.addEventListener('keydown', closeOnEscape);
    return () => {
      window.clearTimeout(timeout);
      window.removeEventListener('keydown', closeOnEscape);
    };
  }, [expiresAt, onClose]);

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(value);
      setCopied(true);
    } catch {
      setCopied(false);
    }
  };

  return (
    <div className="secret-dialog" role="presentation">
      <button
        className="secret-dialog__scrim"
        type="button"
        onClick={onClose}
        aria-label="关闭 Key 显示"
      />
      <section
        className="panel secret-dialog__card"
        role="dialog"
        aria-modal="true"
        aria-labelledby="secret-title"
      >
        <div className="secret-dialog__icon">
          <KeyRound size={24} />
        </div>
        <span className="eyebrow">60 秒后关闭</span>
        <h2 id="secret-title">{title}</h2>
        <code className="secret-value">{value}</code>
        {children}
        <div className="secret-dialog__actions">
          <button className="button button--primary" type="button" onClick={() => void copy()}>
            {copied ? <Check size={16} /> : <Clipboard size={16} />}
            {copied ? '已复制' : '复制到剪贴板'}
          </button>
          <button className="button button--secondary" type="button" onClick={onClose}>
            关闭并清除
          </button>
        </div>
      </section>
    </div>
  );
}

function RotationDialog({
  resource,
  onCancel,
  onRotate,
}: {
  resource: APIKeyResource;
  onCancel: () => void;
  onRotate: (seconds: number) => Promise<void>;
}) {
  const [seconds, setSeconds] = useState('300');
  const [pending, setPending] = useState(false);
  const pendingSubmission = useRef(false);
  const [error, setError] = useState('');
  const submit = async (event: FormEvent) => {
    event.preventDefault();
    if (pendingSubmission.current) return;
    const parsed = seconds.trim() ? Number(seconds) : Number.NaN;
    if (!Number.isInteger(parsed) || parsed < 0 || parsed > 86_400) {
      setError('重叠时间必须是 0–86400 秒。');
      return;
    }
    pendingSubmission.current = true;
    setPending(true);
    try {
      await onRotate(parsed);
    } catch (cause) {
      setError(adminErrorMessage(cause));
    } finally {
      pendingSubmission.current = false;
      setPending(false);
    }
  };
  return (
    <div className="secret-dialog" role="presentation">
      <button
        className="secret-dialog__scrim"
        type="button"
        onClick={onCancel}
        aria-label="取消轮换"
        disabled={pending}
      />
      <section
        className="panel secret-dialog__card"
        role="dialog"
        aria-modal="true"
        aria-labelledby="rotate-title"
      >
        <div className="secret-dialog__icon">
          <RotateCw size={24} />
        </div>
        <h2 id="rotate-title">轮换 {resource.name}</h2>
        <p>选择旧 Key 的有效时长。</p>
        {error && (
          <div className="form-alert" role="alert">
            <AlertTriangle size={16} />
            <span>{error}</span>
          </div>
        )}
        <form className="rotation-form" onSubmit={(event) => void submit(event)}>
          <div className="form-field">
            <label htmlFor="rotation-overlap">旧 Key 重叠秒数</label>
            <input
              id="rotation-overlap"
              type="number"
              min="0"
              max="86400"
              value={seconds}
              onChange={(event) => setSeconds(event.target.value)}
              disabled={pending}
            />
          </div>
          <div className="secret-dialog__actions">
            <button className="button button--primary" type="submit" disabled={pending}>
              <RotateCw size={16} />
              {pending ? '正在轮换…' : '轮换并显示新 Key'}
            </button>
            <button
              className="button button--secondary"
              type="button"
              onClick={onCancel}
              disabled={pending}
            >
              取消
            </button>
          </div>
        </form>
      </section>
    </div>
  );
}

export default function APIKeysPage() {
  const [view, setView] = useState<'cards' | 'list'>(() => {
    try {
      return localStorage.getItem('tokenmanager.keyView') === 'list' ? 'list' : 'cards';
    } catch {
      return 'cards';
    }
  });
  const [activity, setActivity] = useState(new Map<string, KeyActivity>());
  const [activityError, setActivityError] = useState('');
  const changeView = (next: 'cards' | 'list') => {
    setView(next);
    try {
      localStorage.setItem('tokenmanager.keyView', next);
    } catch {
      /* In-memory view. */
    }
  };
  const [items, setItems] = useState<APIKeyResource[]>([]);
  const [logicalModels, setLogicalModels] = useState<LogicalModelResource[]>([]);
  const [revokedItems, setRevokedItems] = useState<RevokedAPIKey[] | null>(null);
  const [keysReady, setKeysReady] = useState(false);
  const [modelsReady, setModelsReady] = useState(false);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [editorOpen, setEditorOpen] = useState(false);
  const [editing, setEditing] = useState<APIKeyResource | null>(null);
  const [busyID, setBusyID] = useState('');
  const [listeners, setListeners] = useState<InferenceListeners | null>();
  const [secret, setSecret] = useState<{
    title: string;
    value: string;
    expiresAt: number;
    scopes: APIKeyScope[];
  } | null>(null);
  const [rotationTarget, setRotationTarget] = useState<APIKeyResource | null>(null);
  const [rotationPending, setRotationPending] = useState(false);
  const active = useRef(true);
  const loadAttempt = useRef(0);
  const listenerAttempt = useRef(0);
  const rotationAttempt = useRef(0);
  const rotationInFlight = useRef(false);
  const closeSecret = useCallback(() => setSecret(null), []);

  useEffect(() => {
    active.current = true;
    return () => {
      active.current = false;
      loadAttempt.current += 1;
      rotationAttempt.current += 1;
    };
  }, []);

  const load = useCallback(async (signal?: AbortSignal, background = false) => {
    const fetcher = signal ? withSignal(signal) : undefined;
    const attempt = ++loadAttempt.current;
    if (!background) {
      setLoading(true);
      setError('');
    }
    const listenerRequest = ++listenerAttempt.current;
    const endpoints = getInferenceListeners(fetcher).then(
      (value) => {
        if (active.current && !signal?.aborted && listenerRequest === listenerAttempt.current)
          setListeners(value);
      },
      () => {
        if (active.current && !signal?.aborted && listenerRequest === listenerAttempt.current)
          setListeners(null);
      },
    );
    const [keys, models, stats, revoked] = await Promise.allSettled([
      listAPIKeys(fetcher),
      listLogicalModels(fetcher),
      getKeyActivity(fetcher),
      listRevokedAPIKeys(fetcher),
    ]);
    if (!active.current || signal?.aborted || attempt !== loadAttempt.current) return;
    if (stats.status === 'fulfilled') {
      setActivity(stats.value);
      setActivityError('');
    } else setActivityError('活跃度读取失败');
    setKeysReady(keys.status === 'fulfilled');
    setModelsReady(models.status === 'fulfilled');
    setItems(keys.status === 'fulfilled' ? keys.value : []);
    setLogicalModels(models.status === 'fulfilled' ? models.value : []);
    setRevokedItems(revoked.status === 'fulfilled' ? revoked.value : null);
    setError(
      [
        keys.status === 'rejected' && `API Key 列表：${adminErrorMessage(keys.reason)}`,
        models.status === 'rejected' && `逻辑模型列表：${adminErrorMessage(models.reason)}`,
      ]
        .filter(Boolean)
        .join('；'),
    );
    setLoading(false);
    await endpoints;
  }, []);

  const refreshPage = usePagePolling(load, 0, true, Boolean(busyID) || rotationPending);
  useEffect(() => () => setSecret(null), []);

  const scopes = useMemo(() => new Set(items.flatMap((item) => item.scopes)).size, [items]);
  const highPriority = items.filter((item) => item.priority <= 3).length;

  const replace = (resource: APIKeyResource) => {
    loadAttempt.current += 1;
    setLoading(false);
    setItems((current) => {
      const exists = current.some((item) => item.id === resource.id);
      const next = exists
        ? current.map((item) =>
            item.id === resource.id && item.revision <= resource.revision ? resource : item,
          )
        : [...current, resource];
      return next.sort((left, right) => left.name.localeCompare(right.name, 'zh-CN'));
    });
    setEditorOpen(false);
    setEditing(null);
    setNotice('访问策略已保存。');
  };

  const conflict = async (message: string) => {
    setEditorOpen(false);
    setEditing(null);
    await load();
    setError(message);
  };

  const reveal = async (resource: APIKeyResource) => {
    setBusyID(resource.id);
    setError('');
    try {
      const issued = await revealAPIKey(resource.id);
      if (!active.current) return;
      replace(issued.resource);
      setNotice('');
      setSecret({
        title: `${resource.name} 的 API Key`,
        scopes: issued.resource.scopes,
        value: issued.api_key,
        expiresAt: Date.now() + 60_000,
      });
    } catch (cause) {
      setError(adminErrorMessage(cause));
    } finally {
      setBusyID('');
    }
  };

  const rotate = async (seconds: number) => {
    if (!rotationTarget || rotationInFlight.current) return;
    const target = rotationTarget;
    const attempt = ++rotationAttempt.current;
    rotationInFlight.current = true;
    setRotationPending(true);
    try {
      const issued = await rotateAPIKey(target.id, target.revision, seconds);
      if (!active.current || attempt !== rotationAttempt.current) return;
      replace(issued.resource);
      setNotice('');
      setRotationTarget(null);
      setSecret({
        title: `${target.name} 的新 API Key`,
        scopes: issued.resource.scopes,
        value: issued.api_key,
        expiresAt: Date.now() + 60_000,
      });
    } catch (cause) {
      if (active.current && attempt === rotationAttempt.current) {
        await load();
        if (active.current && attempt === rotationAttempt.current) {
          setRotationTarget(null);
          setError(adminErrorMessage(cause));
        }
      }
      throw cause;
    } finally {
      if (active.current && attempt === rotationAttempt.current) {
        rotationInFlight.current = false;
        setRotationPending(false);
      }
    }
  };

  const togglePause = async (resource: APIKeyResource) => {
    setBusyID(resource.id);
    setError('');
    try {
      const next = await setKeyPaused(resource.id, resource.revision, !resource.paused);
      setItems((current) => current.map((item) => (item.id === next.id ? next : item)));
      setNotice(next.paused ? 'Key 已暂停' : 'Key 已恢复');
    } catch (cause) {
      if (cause instanceof AdminApiError && cause.code === 'revision_conflict') await load();
      setError(adminErrorMessage(cause));
    } finally {
      setBusyID('');
    }
  };

  const revoke = async (resource: APIKeyResource) => {
    if (!window.confirm(`确定撤销“${resource.name}”？撤销后新请求会立即失败，且 Key 不再可查看。`))
      return;
    setBusyID(resource.id);
    setError('');
    try {
      await revokeAPIKey(resource.id, resource.revision);
      setItems((current) => current.filter((item) => item.id !== resource.id));
      setNotice(`已撤销 ${resource.name}。`);
    } catch (cause) {
      if (cause instanceof AdminApiError && cause.code === 'revision_conflict') await load();
      setError(adminErrorMessage(cause));
    } finally {
      setBusyID('');
    }
  };

  // 清除已撤销且无引用 Key 的配置与未计费数据（0.2.9）；账单历史或保留
  // 请求明细会以 409 中文提示拒绝。
  const purge = async (item: RevokedAPIKey) => {
    if (
      !window.confirm(
        `确定清除“${item.name}”的额度配置与未计费数据？此操作不可恢复；账本与发票等财务记录不受影响。`,
      )
    )
      return;
    setBusyID(item.id);
    setError('');
    try {
      await purgeAPIKey(item.id);
      setNotice(`已清除 ${item.name} 的数据。`);
      await load();
    } catch (cause) {
      setError(adminErrorMessage(cause));
    } finally {
      setBusyID('');
    }
  };

  const actions = (resource: APIKeyResource) => (
    <div className="key-card__actions">
      <button
        className="button button--secondary"
        type="button"
        onClick={() => void reveal(resource)}
        disabled={busyID !== '' || rotationPending}
      >
        <Eye size={15} />
        查看 Key
      </button>
      <button
        className="icon-button"
        type="button"
        onClick={() => {
          setEditing(resource);
          setEditorOpen(true);
        }}
        disabled={!modelsReady || busyID !== '' || rotationPending}
        aria-label={`编辑 ${resource.name}`}
      >
        <Pencil size={16} />
      </button>
      <button
        className="icon-button"
        type="button"
        onClick={() => setRotationTarget(resource)}
        disabled={busyID !== '' || rotationPending}
        aria-label={`轮换 ${resource.name}`}
      >
        <RotateCw size={16} />
      </button>
      <button
        type="button"
        className="button button--secondary"
        disabled={busyID !== '' || rotationPending}
        aria-label={`${resource.paused ? '恢复' : '暂停'} ${resource.name}`}
        onClick={() => void togglePause(resource)}
      >
        {resource.paused ? '恢复' : '暂停'}
      </button>
      <button
        className="icon-button key-card__revoke"
        type="button"
        onClick={() => void revoke(resource)}
        disabled={busyID !== '' || rotationPending}
        aria-label={`撤销 ${resource.name}`}
      >
        <Trash2 size={16} />
      </button>
    </div>
  );
  const activityText = (id: string) => {
    const v = activity.get(id);
    return {
      time: v
        ? v.last_active_at === null
          ? '尚无请求'
          : new Date(v.last_active_at).toLocaleString('zh-CN', { hour12: false })
        : '—',
      requests: v?.requests.toLocaleString() ?? '—',
      tokens: v?.tokens.toLocaleString() ?? '—',
    };
  };
  const bill = (id: string) => (
    <a className="text-button" href={'#/billing?key=' + encodeURIComponent(id)}>
      计费明细
    </a>
  );
  return (
    <div className="page key-page">
      <header className="key-heading">
        <div>
          <h2>API Keys</h2>
        </div>
        <button
          className="button button--primary"
          type="button"
          disabled={loading || !keysReady || !modelsReady || rotationPending}
          onClick={() => {
            setEditing(null);
            setEditorOpen(true);
          }}
        >
          <Plus size={17} />
          创建 API Key
        </button>
      </header>

      {(error || notice) && (
        <div
          className={`backend-feedback ${error ? 'backend-feedback--error' : 'backend-feedback--success'}`}
          role={error ? 'alert' : 'status'}
        >
          {error ? <AlertTriangle size={17} /> : <Check size={17} />}
          <span>{error || notice}</span>
          <button
            type="button"
            onClick={() => {
              setError('');
              setNotice('');
            }}
            aria-label="关闭提示"
          >
            <X size={15} />
          </button>
        </div>
      )}

      <InferenceAddresses listeners={listeners} />
      <section className="key-summary" aria-label="API Key 概况">
        <article>
          <KeyRound size={18} />
          <span>
            活动 Key<strong>{keysReady ? items.length : '—'}</strong>
          </span>
        </article>
        <article>
          <ShieldCheck size={18} />
          <span>
            高优先级<strong>{keysReady ? highPriority : '—'}</strong>
            <small>优先级 0–3</small>
          </span>
        </article>
        <article>
          <RefreshCw size={18} />
          <span>
            已配置协议<strong>{keysReady ? scopes : '—'}</strong>
            <small>OpenAI / Claude</small>
          </span>
        </article>
      </section>

      {keysReady && (
        <APIKeyGroups
          keys={items}
          onChanged={async () => {
            setEditorOpen(false);
            setEditing(null);
            setRotationTarget(null);
            await load();
          }}
        />
      )}

      {editorOpen && keysReady && modelsReady && (
        <KeyEditor
          key={editing?.id ?? 'new'}
          editing={editing}
          logicalModels={logicalModels}
          onCancel={() => {
            setEditorOpen(false);
            setEditing(null);
          }}
          onSaved={replace}
          onIssued={(title, value, scopes) =>
            setSecret({ title, value, scopes, expiresAt: Date.now() + 60_000 })
          }
          onConflict={conflict}
        />
      )}

      <section className="panel key-list" aria-labelledby="key-list-title">
        <div className="key-list__heading">
          <div>
            <h2 id="key-list-title">活动 API Keys</h2>
          </div>
          <div className="view-toggle" role="group" aria-label="Key 视图">
            {(['cards', 'list'] as const).map((v) => (
              <button key={v} type="button" aria-pressed={view === v} onClick={() => changeView(v)}>
                {v === 'cards' ? '卡片' : '列表'}
              </button>
            ))}
          </div>
          <button className="text-button" type="button" onClick={refreshPage} disabled={loading}>
            <RefreshCw size={14} />
            刷新
          </button>
        </div>
        {activityError && (
          <p className="form-alert" role="status">
            {activityError}
          </p>
        )}
        {loading ? (
          <div className="backend-loading" role="status">
            <RefreshCw size={20} className="spin" />
            <span>正在读取 API Keys…</span>
          </div>
        ) : !keysReady ? (
          <p>未能读取 API Key 列表，请刷新重试。</p>
        ) : items.length === 0 ? (
          <div className="backend-empty">
            <span>
              <KeyRound size={23} />
            </span>
            <h3>尚未创建 API Key</h3>
          </div>
        ) : view === 'list' ? (
          <div className="key-table-wrap">
            <table className="key-table">
              <thead>
                <tr>
                  {['Key', '状态', '最大并发', '最近活跃', '24h 请求', '24h Token', '操作'].map(
                    (label) => (
                      <th key={label} scope="col">
                        {label}
                      </th>
                    ),
                  )}
                </tr>
              </thead>
              <tbody>
                {items.map((resource) => (
                  <tr key={resource.id}>
                    <th scope="row">
                      {resource.name}
                      <small>
                        {resource.prefix} · P{resource.priority}
                      </small>
                    </th>
                    <td data-label="状态">
                      {resource.paused
                        ? '已暂停'
                        : resource.expires_at !== null && Number(resource.expires_at) <= Date.now()
                          ? '已过期'
                          : '启用'}
                    </td>
                    <td data-label="最大并发">
                      {concurrencyText(resource.limits.max_concurrency)}
                    </td>
                    <td data-label="最近活跃">{activityText(resource.id).time}</td>
                    <td data-label="24h 请求">{activityText(resource.id).requests}</td>
                    <td data-label="24h Token">{activityText(resource.id).tokens}</td>
                    <td data-label="操作">
                      {actions(resource)}
                      {bill(resource.id)}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <div className="key-grid">
            {items.map((resource) => (
              <article className="key-card" key={resource.id}>
                <div className="key-card__top">
                  <div className="key-card__identity">
                    <span className="key-card__icon">
                      <KeyRound size={18} />
                    </span>
                    <span>
                      <h3>{resource.name}</h3>
                      <code>{resource.prefix}</code>
                    </span>
                  </div>
                  <span
                    className={`priority-chip priority-chip--${resource.priority <= 3 ? 'high' : 'normal'}`}
                  >
                    P{resource.priority}
                  </span>
                </div>
                <div className="key-card__scopes">
                  {resource.paused && <span>已暂停</span>}
                  {resource.scopes.map((scope) => (
                    <span key={scope}>{scope === 'openai' ? 'OpenAI' : 'Claude'}</span>
                  ))}
                </div>
                <dl className="key-card__meta">
                  <div>
                    <dt>最大并发</dt>
                    <dd>{concurrencyText(resource.limits.max_concurrency)}</dd>
                  </div>
                  <div>
                    <dt>模型权限</dt>
                    <dd>{resource.model_grants.length || '无'}</dd>
                  </div>
                  <div>
                    <dt>过期时间</dt>
                    <dd>{formatDate(resource.expires_at)}</dd>
                  </div>
                  <div>
                    <dt>版本</dt>
                    <dd>r{resource.revision}</dd>
                  </div>
                  <div>
                    <dt>最近活跃</dt>
                    <dd>{activityText(resource.id).time}</dd>
                  </div>
                  <div>
                    <dt>24h 请求</dt>
                    <dd>{activityText(resource.id).requests}</dd>
                  </div>
                  <div>
                    <dt>24h Token</dt>
                    <dd>{activityText(resource.id).tokens}</dd>
                  </div>
                </dl>
                {bill(resource.id)}
                {actions(resource)}
              </article>
            ))}
          </div>
        )}
      </section>

      {/* 已撤销 Key（0.2.9）：默认隐藏于活动列表，仅在此提供数据清除。 */}
      <section className="panel key-list" aria-labelledby="revoked-list-title">
        <div className="key-list__heading">
          <div>
            <h2 id="revoked-list-title">已撤销 Key</h2>
          </div>
        </div>
        {!revokedItems ? (
          <p className="key-empty">已撤销 Key 清单不可用。</p>
        ) : revokedItems.length === 0 ? (
          <p className="key-empty">当前没有已撤销的 Key。</p>
        ) : (
          <div className="key-grid">
            {revokedItems.map((item) => (
              <article className="key-card" key={item.id} data-testid={`revoked-key-${item.id}`}>
                <h3>{item.name}</h3>
                <dl className="key-card__meta">
                  <div>
                    <dt>前缀</dt>
                    <dd>{item.prefix}</dd>
                  </div>
                  <div>
                    <dt>状态</dt>
                    <dd>
                      {item.blocked_by === 'billing'
                        ? '有账单历史（保留）'
                        : item.blocked_by === 'requests'
                          ? '有请求明细（保留）'
                          : '可清除数据'}
                    </dd>
                  </div>
                </dl>
                <div className="key-card__actions">
                  {item.purgeable && (
                    <button
                      className="button button--secondary"
                      type="button"
                      onClick={() => void purge(item)}
                      disabled={busyID !== '' || rotationPending}
                    >
                      清除数据
                    </button>
                  )}
                </div>
              </article>
            ))}
          </div>
        )}
      </section>

      {rotationTarget && (
        <RotationDialog
          resource={rotationTarget}
          onCancel={() => {
            if (!rotationInFlight.current) setRotationTarget(null);
          }}
          onRotate={rotate}
        />
      )}
      {secret && (
        <SecretDialog
          title={secret.title}
          value={secret.value}
          expiresAt={secret.expiresAt}
          onClose={closeSecret}
        >
          <InferenceAddresses listeners={listeners} scopes={secret.scopes} />
        </SecretDialog>
      )}
    </div>
  );
}
