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
import { type FormEvent, useCallback, useEffect, useMemo, useState } from 'react';
import {
  AdminApiError,
  type BackendResource,
  type LogicalModelInput,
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
type TargetDraft = { selected: boolean; enabled: boolean; weight: string; maxConcurrency: string };
type TargetDrafts = Record<string, TargetDraft>;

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
          enabled: target?.enabled ?? true,
          weight: String(target?.weight ?? 100),
          maxConcurrency: String(target?.max_concurrency ?? 1),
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
  const [filter, setFilter] = useState('');
  const [error, setError] = useState('');
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    setName(editing?.name ?? '');
    setDescription(editing?.description ?? '');
    setEnabled(editing?.enabled ?? true);
    setTargets(targetDrafts(options, editing));
    setError('');
  }, [editing, options]);

  const visibleOptions = useMemo(() => {
    const query = filter.trim().toLocaleLowerCase();
    if (!query) return options;
    return options.filter(({ backend, model }) =>
      `${backend.name} ${model.upstream_model_id}`.toLocaleLowerCase().includes(query),
    );
  }, [filter, options]);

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
        enabled: draft.enabled,
        weight: Number(draft.weight),
        max_concurrency: Number(draft.maxConcurrency),
      };
    });
    if (
      normalized.some(
        (target) =>
          !Number.isInteger(target.weight) ||
          target.weight < 1 ||
          target.weight > 1000 ||
          !Number.isInteger(target.max_concurrency) ||
          target.max_concurrency < 1 ||
          target.max_concurrency > 1024,
      )
    ) {
      return { error: '权重必须为 1–1000，并发上限必须为 1–1024。' };
    }
    if (enabled && !normalized.some((target) => target.enabled)) {
      return { error: '启用逻辑模型时至少需要一个已启用目标。' };
    }
    return {
      input: {
        name: name.trim(),
        description: description.trim(),
        enabled,
        targets: normalized,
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
          <span className="eyebrow">{editing ? '修改路由池' : '建立稳定模型名'}</span>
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
            <small>调用方使用的稳定 model 值，不应随物理服务迁移而改变。</small>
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
              <small>只有启用且存在可用目标时才会对推理面可见</small>
            </span>
          </label>
        </div>
        <div className="form-field">
          <label htmlFor="logical-model-description">描述</label>
          <input
            id="logical-model-description"
            value={description}
            onChange={(event) => setDescription(event.target.value)}
            placeholder="说明用途与语义等价范围"
            disabled={saving}
          />
        </div>
        <div className="target-picker">
          <div className="target-picker__heading">
            <div>
              <span className="eyebrow">等价目标</span>
              <h3>选择 PhysicalModel</h3>
            </div>
            <input
              aria-label="搜索物理模型"
              value={filter}
              onChange={(event) => setFilter(event.target.value)}
              placeholder="搜索后端或 model id"
            />
          </div>
          {options.length === 0 ? (
            <div className="model-target-empty">
              <Server size={20} />
              <span>尚无已发现的物理模型，请先接入并探测后端。</span>
            </div>
          ) : (
            <div className="target-list">
              {visibleOptions.map(({ backend, model }) => {
                const draft = targets[model.id] ?? {
                  selected: false,
                  enabled: true,
                  weight: '100',
                  maxConcurrency: '1',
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
                          {model.availability === 'available' ? '可用' : '当前不可用'}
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
                      并发
                      <input
                        aria-label={`${model.upstream_model_id} 并发`}
                        type="number"
                        min="1"
                        max="1024"
                        value={draft.maxConcurrency}
                        onChange={(event) =>
                          setTarget(model.id, { maxConcurrency: event.target.value })
                        }
                        disabled={!draft.selected || saving}
                      />
                    </label>
                  </article>
                );
              })}
            </div>
          )}
        </div>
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

  const load = useCallback(async () => {
    setLoading(true);
    setError('');
    try {
      const [logical, backends] = await Promise.all([listLogicalModels(), listBackends()]);
      const modelPages = await Promise.all(
        backends.map(async (backend) => ({ backend, models: await listBackendModels(backend.id) })),
      );
      setItems(logical);
      setPhysical(
        modelPages
          .flatMap(({ backend, models }) => models.map((model) => ({ backend, model })))
          .sort((left, right) =>
            `${left.backend.name}/${left.model.upstream_model_id}`.localeCompare(
              `${right.backend.name}/${right.model.upstream_model_id}`,
            ),
          ),
      );
    } catch (cause) {
      setError(adminErrorMessage(cause));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => void load(), [load]);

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
  const availableTargets = physical.filter(
    ({ model }) => model.availability === 'available',
  ).length;

  return (
    <div className="page model-page">
      <header className="model-heading">
        <div>
          <span className="eyebrow">模型目录 · 路由入口</span>
          <h2>模型与路由</h2>
          <p>将语义等价的物理模型组合成稳定 LogicalModel，对外隐藏后端地址和迁移细节。</p>
        </div>
        <button
          className="button button--primary"
          type="button"
          onClick={() => {
            setEditing(null);
            setEditorOpen(true);
          }}
          disabled={physical.length === 0}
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
      <section className="model-summary" aria-label="模型路由概况">
        <article>
          <Layers3 size={18} />
          <span>
            LogicalModel<strong>{items.length}</strong>
            <small>{enabledCount} 个已启用</small>
          </span>
        </article>
        <article>
          <Server size={18} />
          <span>
            PhysicalModel<strong>{physical.length}</strong>
            <small>{availableTargets} 个当前可用</small>
          </span>
        </article>
        <article>
          <Route size={18} />
          <span>
            路由目标<strong>{items.reduce((total, item) => total + item.targets.length, 0)}</strong>
            <small>管理员明确确认语义等价</small>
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
            <span className="eyebrow">逻辑目录</span>
            <h2 id="model-list-title">稳定模型入口</h2>
          </div>
          <button
            className="text-button"
            type="button"
            onClick={() => void load()}
            disabled={loading}
          >
            <RefreshCw size={14} />
            刷新
          </button>
        </div>
        {loading ? (
          <div className="backend-loading" role="status">
            <RefreshCw size={20} className="spin" />
            <span>正在组装模型目录…</span>
          </div>
        ) : items.length === 0 ? (
          <div className="backend-empty">
            <span>
              <Layers3 size={23} />
            </span>
            <h3>尚未创建逻辑模型</h3>
            <p>从已发现的 PhysicalModel 中选择语义等价目标，建立稳定入口。</p>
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
                      <p>{resource.description || '未填写描述'}</p>
                    </span>
                  </div>
                  <span
                    className={`model-status model-status--${resource.enabled ? 'enabled' : 'disabled'}`}
                  >
                    {resource.enabled ? '已启用' : '已停用'}
                  </span>
                </div>
                <div className="model-targets">
                  {resource.targets.map((target) => (
                    <span
                      className={
                        target.enabled && target.availability === 'available'
                          ? 'model-target--ready'
                          : ''
                      }
                      key={target.physical_model_id}
                    >
                      {target.backend_name}
                      <strong>{target.upstream_model_id}</strong>
                      <small>
                        W{target.weight} · C{target.max_concurrency}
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
                      disabled={busyID === resource.id}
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
