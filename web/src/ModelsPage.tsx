import { usePagePolling, withSignal } from './pagePolling';
import RouteRulesEditor from './RouteRulesEditor';
import {
  AlertTriangle,
  Check,
  Layers3,
  Pencil,
  Plus,
  RefreshCw,
  Route,
  Server,
  Trash2,
  X,
} from 'lucide-react';
import { type FormEvent, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  AdminApiError,
  type BackendResource,
  type LogicalModelInput,
  type RouteRule,
  type LogicalModelResource,
  type PhysicalModelResource,
  adminErrorMessage,
  archiveLogicalModel,
  createLogicalModel,
  listBackendModels,
  listBackends,
  listLogicalModels,
  patchLogicalModel,
} from './adminApi';

type PhysicalOption = { backend: BackendResource; model: PhysicalModelResource };
type TargetDraft = {
  selected: boolean;
  enabled: boolean;
  weight: string;
  maxConcurrency: string;
  tags: string;
  maxImages?: number;
  maxVideos?: number;
  capabilities: Record<string, boolean>;
};
type TargetDrafts = Record<string, TargetDraft>;

function isAvailableInstance({ backend, model }: PhysicalOption): boolean {
  return (
    backend.enabled &&
    (backend.health.state === 'healthy' || backend.health.state === 'degraded') &&
    backend.health.circuit === 'closed' &&
    model.availability === 'available'
  );
}

function capabilitySummary(model: PhysicalModelResource): string {
  const chat = model.metadata.capabilities.chat_completions?.state;
  const streaming = model.metadata.capabilities.streaming?.state;
  const parts = [
    chat === 'supported' ? 'Chat 已识别' : chat === 'unsupported' ? 'Chat 不支持' : 'Chat 待确认',
    streaming === 'supported'
      ? '流式已识别'
      : streaming === 'unsupported'
        ? '流式不支持'
        : '流式待确认',
  ];
  if (model.metadata.context_window_tokens) {
    parts.push(`${model.metadata.context_window_tokens.value.toLocaleString()} context`);
  }
  return parts.join(' · ');
}

function targetDrafts(
  options: PhysicalOption[],
  editing: LogicalModelResource | null,
): TargetDrafts {
  const current = new Map(editing?.targets.map((target) => [target.physical_model_id, target]));
  return Object.fromEntries(
    options.map(({ model }) => {
      const target = current.get(model.id);
      return [
        model.id,
        {
          selected: Boolean(target),
          maxImages: target?.policy?.max_images,
          maxVideos: target?.policy?.max_videos,
          tags: target?.policy?.tags?.join(', ') ?? '',
          capabilities: target?.policy?.capabilities ?? {},
          enabled: target?.enabled ?? true,
          weight: String(target?.weight ?? 100),
          maxConcurrency: target && !target.auto_concurrency ? String(target.max_concurrency) : '',
        },
      ];
    }),
  );
}

function ModelEditor({
  options,
  editing,
  onCancel,
  onSaved,
  onConflict,
}: {
  options: PhysicalOption[];
  editing: LogicalModelResource | null;
  onCancel: () => void;
  onSaved: (resource: LogicalModelResource) => void;
  onConflict: (message: string) => Promise<void>;
}) {
  const [name, setName] = useState(editing?.name ?? '');
  const [description, setDescription] = useState(editing?.description ?? '');
  const [enabled, setEnabled] = useState(editing?.enabled ?? true);
  const [targets, setTargets] = useState<TargetDrafts>(() => targetDrafts(options, editing));
  const [rules, setRules] = useState<RouteRule[]>(editing?.rules ?? []);
  const [showRules, setShowRules] = useState(false);
  const [filter, setFilter] = useState('');
  const [error, setError] = useState('');
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    setName(editing?.name ?? '');
    setDescription(editing?.description ?? '');
    setEnabled(editing?.enabled ?? true);
    setTargets(targetDrafts(options, editing));
    setRules(editing?.rules ?? []);
    setError('');
  }, [editing, options]);

  const visibleOptions = useMemo(() => {
    const query = filter.trim().toLocaleLowerCase();
    return options.filter((option) => {
      const { backend, model } = option;
      return (
        (isAvailableInstance(option) || targets[model.id]?.selected) &&
        `${backend.name} ${model.upstream_model_id}`.toLocaleLowerCase().includes(query)
      );
    });
  }, [filter, options, targets]);

  const setTarget = (id: string, patch: Partial<TargetDraft>) => {
    setTargets((current) => ({ ...current, [id]: { ...current[id], ...patch } }));
  };

  const buildInput = (): { input?: LogicalModelInput; error?: string } => {
    if (!name.trim()) return { error: '请输入对外逻辑模型名。' };
    const selected = options.filter(({ model }) => targets[model.id]?.selected);
    if (selected.length === 0) return { error: '至少选择一个物理模型目标。' };
    const normalized = selected.map(({ model }) => {
      const draft = targets[model.id];
      return {
        physical_model_id: model.id,
        ...(draft.maxImages ||
        draft.maxVideos ||
        draft.tags.trim() ||
        Object.keys(draft.capabilities).length
          ? {
              policy: {
                max_images: draft.maxImages,
                max_videos: draft.maxVideos,
                tags: draft.tags
                  .split(/[,，]/)
                  .map((t) => t.trim())
                  .filter(Boolean),
                capabilities: draft.capabilities,
              },
            }
          : {}),
        enabled: draft.enabled,
        weight: Number(draft.weight),
        max_concurrency: Number(draft.maxConcurrency),
        ...(draft.maxConcurrency === '' ? { auto_concurrency: true } : {}),
      };
    });
    if (
      normalized.some(
        (target) =>
          !Number.isInteger(target.weight) ||
          target.weight < 1 ||
          target.weight > 1000 ||
          !Number.isInteger(target.max_concurrency) ||
          (!target.auto_concurrency && target.max_concurrency < 1) ||
          target.max_concurrency > 1024,
      )
    ) {
      return { error: '权重必须为 1–1000，并发上限必须为 1–1024。' };
    }
    if (
      rules.some(
        (rule) =>
          (!rule.target_ids.length &&
            !rule.target_tags?.length &&
            !rule.capabilities?.length &&
            !rule.required_capabilities?.length) ||
          rule.target_ids.some(
            (id) => !normalized.some((target) => target.physical_model_id === id),
          ),
      )
    )
      return { error: '每条规则至少需要一个已选目标。' };
    if (enabled && !normalized.some((target) => target.enabled)) {
      return { error: '启用逻辑模型时至少需要一个已启用目标。' };
    }
    return {
      input: {
        name: name.trim(),
        description: description.trim(),
        enabled,
        targets: normalized,
        ...(rules.length || editing?.rules?.length ? { rules } : {}),
      },
    };
  };

  const submit = async (event: FormEvent) => {
    event.preventDefault();
    const parsed = buildInput();
    if (!parsed.input) {
      setError(parsed.error ?? '请检查模型池配置。');
      return;
    }
    setSaving(true);
    setError('');
    try {
      const saved = editing
        ? await patchLogicalModel(editing.id, { revision: editing.revision, ...parsed.input })
        : await createLogicalModel(parsed.input);
      onSaved(saved);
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
    <section className="panel model-editor" aria-labelledby="model-editor-title">
      <div className="panel__heading">
        <div>
          <h2 id="model-editor-title">{editing ? `编辑 ${editing.name}` : '创建逻辑模型'}</h2>
        </div>
        <button
          className="icon-button"
          type="button"
          onClick={onCancel}
          aria-label="关闭逻辑模型表单"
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
      <form className="model-form" onSubmit={(event) => void submit(event)} noValidate>
        <div className="form-row">
          <div className="form-field">
            <label htmlFor="logical-model-name">对外模型 ID</label>
            <input
              id="logical-model-name"
              value={name}
              onChange={(event) => setName(event.target.value)}
              placeholder="例如：chat/default"
              disabled={saving}
            />
          </div>
          <label className="backend-toggle model-toggle">
            <input
              type="checkbox"
              checked={enabled}
              onChange={(event) => setEnabled(event.target.checked)}
              disabled={saving}
            />
            <span>
              <strong>启用该逻辑模型</strong>
            </span>
          </label>
        </div>
        <div className="form-field">
          <label htmlFor="logical-model-description">描述</label>
          <input
            id="logical-model-description"
            value={description}
            onChange={(event) => setDescription(event.target.value)}
            placeholder="模型用途"
            disabled={saving}
          />
        </div>
        <div className="target-picker">
          <div className="target-picker__heading">
            <div>
              <h3>选择物理模型</h3>
              {Object.values(targets).some((t) => t.selected && t.maxConcurrency !== '') && (
                <button
                  type="button"
                  className="text-button"
                  disabled={saving}
                  onClick={() =>
                    setTargets((current) =>
                      Object.fromEntries(
                        Object.entries(current).map(([id, t]) => [
                          id,
                          t.selected ? { ...t, maxConcurrency: '' } : t,
                        ]),
                      ),
                    )
                  }
                >
                  全部使用自动并发
                </button>
              )}
            </div>
            <input
              aria-label="搜索物理模型"
              value={filter}
              onChange={(event) => setFilter(event.target.value)}
              placeholder="搜索后端或 model id"
            />
          </div>
          {visibleOptions.length === 0 ? (
            <div className="model-target-empty">
              <Server size={20} />
              <span>{options.length === 0 ? '尚无已发现的物理模型' : '没有匹配的实例'}</span>
            </div>
          ) : (
            <div className="target-list">
              {visibleOptions.map((option) => {
                const { backend, model } = option;
                const available = isAvailableInstance(option);
                const report = model.metadata.reported_concurrency;
                const detected =
                  model.detected_concurrency ??
                  (Math.abs(Date.now() - model.last_seen_at) <= 300000 ? report?.value : 0);
                const capacitySource =
                  report?.source === 'vllm_kv_cache_max_concurrency' ? 'KV 估算' : '后端上报';
                const draft = targets[model.id] ?? {
                  selected: false,
                  enabled: true,
                  weight: '100',
                  maxConcurrency: '',
                };
                return (
                  <article
                    className={`target-row ${draft.selected ? 'target-row--selected' : ''}`}
                    key={model.id}
                  >
                    <label className="target-row__select">
                      <input
                        type="checkbox"
                        checked={draft.selected}
                        onChange={(event) =>
                          setTarget(model.id, { selected: event.target.checked })
                        }
                        disabled={saving}
                      />
                      <span>
                        <strong>{model.upstream_model_id}</strong>
                        <small>
                          {backend.name} ·{' '}
                          {available ? '可用' : backend.enabled ? '后端离线' : '后端停用'}
                          {detected
                            ? ` · ${available ? '' : '上次'}${capacitySource} ${detected}`
                            : ''}
                        </small>
                        <small className="target-row__capabilities">
                          {capabilitySummary(model)}
                        </small>
                      </span>
                    </label>
                    <label className="target-row__enabled">
                      <input
                        type="checkbox"
                        checked={draft.enabled}
                        onChange={(event) => setTarget(model.id, { enabled: event.target.checked })}
                        disabled={!draft.selected || saving}
                      />
                      参与路由
                    </label>
                    <label>
                      权重
                      <input
                        aria-label={`${model.upstream_model_id} 权重`}
                        type="number"
                        min="1"
                        max="1000"
                        value={draft.weight}
                        onChange={(event) => setTarget(model.id, { weight: event.target.value })}
                        disabled={!draft.selected || saving}
                      />
                    </label>
                    <label>
                      {draft.maxConcurrency ? '手动并发' : '自动并发'}
                      <input
                        aria-label={`${model.upstream_model_id} 并发`}
                        type="number"
                        min="1"
                        max="1024"
                        placeholder={available ? String(detected || 1) : '离线'}
                        value={draft.maxConcurrency}
                        onChange={(event) =>
                          setTarget(model.id, { maxConcurrency: event.target.value })
                        }
                        disabled={!draft.selected || saving}
                      />
                    </label>
                    <details className="target-policy">
                      <summary>标签与能力</summary>
                      <div className="target-policy-grid">
                        <label className="form-field">
                          目标标签
                          <input
                            placeholder="gpu, long-context"
                            disabled={!draft.selected || saving}
                            value={draft.tags}
                            onChange={(e) => setTarget(model.id, { tags: e.target.value })}
                          />
                        </label>
                        {Object.entries({
                          streaming: '流式',
                          tool_calling: '工具',
                          vision: '图片',
                          video: '视频',
                          chat_completions: '对话',
                        }).map(([k, label]) => (
                          <label className="form-field" key={k}>
                            {label}
                            <select
                              disabled={!draft.selected || saving}
                              value={
                                draft.capabilities[k] === undefined
                                  ? 'auto'
                                  : String(draft.capabilities[k])
                              }
                              onChange={(e) => {
                                const caps = { ...draft.capabilities };
                                if (e.target.value === 'auto') delete caps[k];
                                else caps[k] = e.target.value === 'true';
                                setTarget(model.id, { capabilities: caps });
                              }}
                            >
                              <option value="auto">自动</option>
                              <option value="true">支持</option>
                              <option value="false">不支持</option>
                            </select>
                          </label>
                        ))}
                      </div>
                    </details>
                  </article>
                );
              })}
            </div>
          )}
        </div>
        <details
          className="route-rules"
          onToggle={(event) => setShowRules(event.currentTarget.open)}
        >
          <summary>路由规则{rules.length ? ` · ${rules.length}` : ''}</summary>
          {showRules && (
            <RouteRulesEditor
              rules={rules}
              change={setRules}
              savedID={editing?.id}
              disabled={saving}
              targets={options
                .filter(({ model }) => targets[model.id]?.selected)
                .map(({ model, backend }) => ({
                  id: model.id,
                  name: backend.name + ' / ' + model.upstream_model_id,
                }))}
            />
          )}
        </details>
        <div className="key-form__actions">
          <button
            className="button button--primary"
            type="submit"
            disabled={saving || options.length === 0}
          >
            <Route size={16} />
            {saving ? '正在保存…' : editing ? '保存模型池' : '创建逻辑模型'}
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

export default function ModelsPage() {
  const [items, setItems] = useState<LogicalModelResource[]>([]);
  const [physical, setPhysical] = useState<PhysicalOption[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [editorOpen, setEditorOpen] = useState(false);
  const [editing, setEditing] = useState<LogicalModelResource | null>(null);
  const [busyID, setBusyID] = useState('');

  const generation = useRef(0);
  const [logicalState, setLogicalState] = useState<'loading' | 'ready' | 'error'>('loading');
  const [physicalReady, setPhysicalReady] = useState(false);
  const [catalogIssue, setCatalogIssue] = useState('');

  const load = useCallback(async (signal?: AbortSignal, background = false) => {
    const fetcher = signal ? withSignal(signal) : undefined;
    const current = ++generation.current;
    const active = () => current === generation.current && !signal?.aborted;
    if (!background) {
      setLoading(true);
      setLogicalState('loading');
      setPhysicalReady(false);
      setCatalogIssue('');
      setError('');
    }
    const logical = listLogicalModels(fetcher)
      .then((models) => {
        if (active()) {
          setItems(models);
          setLogicalState('ready');
        }
      })
      .catch((cause) => {
        if (active()) {
          setLogicalState('error');
          setError(adminErrorMessage(cause));
        }
      });
    const catalog = listBackends(fetcher)
      .then(async (backends) => {
        const pages = await Promise.allSettled(
          backends.map((backend) => listBackendModels(backend.id, fetcher)),
        );
        if (!active()) return;
        const missing: string[] = [];
        const options = pages.flatMap((result, index) => {
          const backend = backends[index];
          if (result.status === 'rejected') {
            missing.push(backend.name);
            return [];
          }
          return result.value
            .filter((model) => model.availability === 'available')
            .map((model) => ({ backend, model }));
        });
        setPhysical(
          options.sort((l, r) =>
            (l.backend.name + '/' + l.model.upstream_model_id).localeCompare(
              r.backend.name + '/' + r.model.upstream_model_id,
            ),
          ),
        );
        setPhysicalReady(missing.length === 0);
        setCatalogIssue(missing.length ? '物理目录加载失败：' + missing.join('、') + '。' : '');
      })
      .catch((cause) => {
        if (active()) {
          setPhysical([]);
          setPhysicalReady(false);
          setCatalogIssue('后端目录加载失败：' + adminErrorMessage(cause));
        }
      });
    await Promise.all([logical, catalog]);
    if (active()) setLoading(false);
  }, []);

  const refreshPage = usePagePolling(load, 0, true, editorOpen || Boolean(busyID));

  const replace = (resource: LogicalModelResource) => {
    setItems((current) => {
      const next = current.some((item) => item.id === resource.id)
        ? current.map((item) => (item.id === resource.id ? resource : item))
        : [...current, resource];
      return next.sort((left, right) => left.name.localeCompare(right.name));
    });
    setEditorOpen(false);
    setEditing(null);
    setNotice(`已保存 ${resource.name}。`);
  };

  const conflict = async (message: string) => {
    setEditorOpen(false);
    setEditing(null);
    await load();
    setError(message);
  };

  const archive = async (resource: LogicalModelResource) => {
    if (!window.confirm(`确定归档“${resource.name}”？它将不再对推理调用方可见。`)) return;
    setBusyID(resource.id);
    setError('');
    try {
      await archiveLogicalModel(resource.id, resource.revision);
      setItems((current) => current.filter((item) => item.id !== resource.id));
      setNotice(`已归档 ${resource.name}。`);
    } catch (cause) {
      if (cause instanceof AdminApiError && cause.code === 'revision_conflict') await load();
      setError(adminErrorMessage(cause));
    } finally {
      setBusyID('');
    }
  };

  const enabledCount = items.filter((item) => item.enabled).length;
  const availableInstances = physical.filter(isAvailableInstance);
  const servingIDs = new Set(availableInstances.map(({ model }) => model.id));
  const modelKinds = new Set(availableInstances.map(({ model }) => model.upstream_model_id)).size;

  return (
    <div className="page model-page">
      <header className="model-heading">
        <div>
          <h2>模型与路由</h2>
        </div>
        <button
          className="button button--primary"
          type="button"
          onClick={() => {
            setEditing(null);
            setEditorOpen(true);
          }}
          disabled={!physicalReady || logicalState !== 'ready' || physical.length === 0}
        >
          <Plus size={17} />
          创建逻辑模型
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
      {catalogIssue && (
        <div className="backend-feedback backend-feedback--error" role="alert">
          <AlertTriangle size={17} />
          <span>{catalogIssue}</span>
        </div>
      )}
      <section className="model-summary" aria-label="模型路由概况">
        <article>
          <Layers3 size={18} />
          <span>
            逻辑模型<strong>{logicalState === 'ready' ? items.length : '—'}</strong>
            <small>{logicalState === 'ready' ? enabledCount + ' 个已启用' : '—'}</small>
          </span>
        </article>
        <article>
          <Server size={18} />
          <span>
            可用模型实例<strong>{physicalReady ? availableInstances.length : '—'}</strong>
            <small>
              {physicalReady ? modelKinds + ' 种模型' : loading ? '正在读取目录' : '目录不完整'}
            </small>
          </span>
        </article>
        <article>
          <Route size={18} />
          <span>
            路由目标
            <strong>
              {logicalState === 'ready'
                ? items.reduce((total, item) => total + item.targets.length, 0)
                : '—'}
            </strong>
          </span>
        </article>
      </section>
      {editorOpen && (
        <ModelEditor
          key={editing?.id ?? 'new'}
          options={physical}
          editing={editing}
          onCancel={() => {
            setEditorOpen(false);
            setEditing(null);
          }}
          onSaved={replace}
          onConflict={conflict}
        />
      )}
      <section className="panel model-list" aria-labelledby="model-list-title">
        <div className="key-list__heading">
          <div>
            <h2 id="model-list-title">逻辑模型</h2>
          </div>
          <button
            className="text-button"
            type="button"
            onClick={refreshPage}
            disabled={loading || editorOpen || Boolean(busyID)}
          >
            <RefreshCw size={14} />
            刷新
          </button>
        </div>
        {logicalState === 'loading' ? (
          <div className="backend-loading" role="status">
            <RefreshCw size={20} className="spin" />
            <span>正在组装模型目录…</span>
          </div>
        ) : logicalState === 'error' ? (
          <p className="management-empty">逻辑模型目录未能加载。请刷新重试。</p>
        ) : items.length === 0 ? (
          <div className="backend-empty">
            <span>
              <Layers3 size={23} />
            </span>
            <h3>尚未创建逻辑模型</h3>
          </div>
        ) : (
          <div className="model-grid">
            {items.map((resource) => (
              <article className="model-card" key={resource.id}>
                <div className="model-card__top">
                  <div className="key-card__identity">
                    <span className="key-card__icon">
                      <Layers3 size={18} />
                    </span>
                    <span>
                      <h3>{resource.name}</h3>
                      {resource.description && <p>{resource.description}</p>}
                    </span>
                  </div>
                  <span
                    className={`model-status model-status--${resource.enabled ? 'enabled' : 'disabled'}`}
                  >
                    {resource.enabled ? '已启用' : '已停用'}
                  </span>
                </div>
                <div className="model-targets">
                  {resource.targets.length === 0 && <small>暂无路由目标</small>}
                  {resource.targets.map((target) => (
                    <span
                      className={
                        target.enabled && servingIDs.has(target.physical_model_id)
                          ? 'model-target--ready'
                          : ''
                      }
                      key={target.physical_model_id}
                    >
                      {target.backend_name}
                      <strong>{target.upstream_model_id}</strong>
                      <small>
                        权重 {target.weight} · {target.auto_concurrency ? '自动并发' : '并发'}{' '}
                        {target.max_concurrency}
                        {physicalReady && !servingIDs.has(target.physical_model_id)
                          ? ' · 离线'
                          : ''}
                      </small>
                    </span>
                  ))}
                </div>
                <div className="model-card__footer">
                  <span>
                    r{resource.revision} ·{' '}
                    {resource.targets.filter((target) => target.enabled).length}/
                    {resource.targets.length} 目标启用
                  </span>
                  <div>
                    <button
                      className="button button--secondary"
                      type="button"
                      onClick={() => {
                        setEditing(resource);
                        setEditorOpen(true);
                      }}
                      disabled={!physicalReady || busyID === resource.id}
                    >
                      <Pencil size={15} />
                      编辑
                    </button>
                    <button
                      className="icon-button model-card__archive"
                      type="button"
                      onClick={() => void archive(resource)}
                      disabled={busyID === resource.id}
                      aria-label={`归档 ${resource.name}`}
                    >
                      <Trash2 size={16} />
                    </button>
                  </div>
                </div>
              </article>
            ))}
          </div>
        )}
      </section>
    </div>
  );
}
