import {
  Activity,
  ArrowDownLeft,
  ArrowRight,
  ArrowUpRight,
  Bell,
  Check,
  Clock3,
  KeyRound,
  Layers3,
  RefreshCw,
  Server,
  ShieldCheck,
  Zap,
} from 'lucide-react';
import { useEffect, useState } from 'react';
import {
  adminErrorMessage,
  getOverview,
  getRuntimePressure,
  type AuthSession,
  type OverviewReport,
  type RuntimePressure,
} from './adminApi';
import { pageHref } from './navigation';

const format = new Intl.NumberFormat('zh-CN');
const number = (value: number | undefined) => (value === undefined ? '—' : format.format(value));

export default function OverviewPage({ session }: { session: AuthSession }) {
  const [report, setReport] = useState<OverviewReport | null>(null);
  const [pressure, setPressure] = useState<RuntimePressure | null>(null);
  const [pending, setPending] = useState(true);
  const [error, setError] = useState('');
  const [refresh, setRefresh] = useState(0);

  useEffect(() => {
    let active = true;
    let controller: AbortController | null = null;
    const load = async () => {
      if (document.hidden || controller) return;
      controller = new AbortController();
      const current = controller;
      const timeout = window.setTimeout(() => current.abort(), 10000);
      setPending(true);
      const results = await Promise.allSettled([
        getOverview(current.signal),
        getRuntimePressure(undefined, current.signal),
      ]);
      window.clearTimeout(timeout);
      controller = null;
      if (!active) return;
      if (results[0].status === 'fulfilled') setReport(results[0].value);
      if (results[1].status === 'fulfilled') setPressure(results[1].value);
      const failure = results.find((result) => result.status === 'rejected');
      setError(failure?.status === 'rejected' ? adminErrorMessage(failure.reason) : '');
      setPending(false);
    };
    void load();
    const interval = window.setInterval(() => void load(), 30000);
    const onVisible = () => {
      if (!document.hidden) void load();
    };
    document.addEventListener('visibilitychange', onVisible);
    return () => {
      active = false;
      controller?.abort();
      window.clearInterval(interval);
      document.removeEventListener('visibilitychange', onVisible);
    };
  }, [refresh]);

  const usage = report?.usage;
  const inflight = pressure?.targets.reduce((sum, target) => sum + target.inflight, 0);
  const finalized = usage ? usage.succeeded + usage.failed + usage.canceled : 0;
  const success =
    usage && finalized > 0 ? `${((usage.succeeded / finalized) * 100).toFixed(1)}%` : '—';
  const coverage =
    usage && usage.requests > 0
      ? `${((usage.metered_requests / usage.requests) * 100).toFixed(1)}%`
      : '—';
  const metrics = [
    {
      label: '健康后端',
      value: number(report?.healthy_backends),
      detail: report ? `共 ${report.backends} 个后端 · 健康且启用` : '等待状态快照',
      icon: Server,
      tone: 'green',
    },
    {
      label: '逻辑模型',
      value: number(report?.logical_models),
      detail: report ? `${report.active_keys} 个未过期 API Key` : '等待资源统计',
      icon: Layers3,
      tone: 'blue',
    },
    {
      label: '正在排队',
      value: number(pressure?.queue.waiting),
      detail: inflight === undefined ? '等待调度快照' : `${inflight} 个请求正在执行`,
      icon: Clock3,
      tone: 'amber',
    },
    {
      label: '24 小时 Token',
      value: number(usage?.total_tokens),
      detail: usage ? `${number(usage.requests)} 次请求 · 已计量用量` : '等待读取用量',
      icon: Zap,
      tone: 'violet',
    },
  ];
  const steps = [
    {
      label: '接入推理后端',
      detail: '登记服务地址，启用并通过健康检查',
      done: report ? report.healthy_backends > 0 : null,
      href: pageHref('backends'),
    },
    {
      label: '配置逻辑模型',
      detail: '将发现的模型加入路由池',
      done: report ? report.logical_models > 0 : null,
      href: pageHref('models'),
    },
    {
      label: '创建调用凭据',
      detail: '为 Agent 或 Chatbot 分配模型权限',
      done: report ? report.active_keys > 0 : null,
      href: pageHref('keys'),
    },
  ];

  return (
    <div className="page page--overview">
      <section className="overview-welcome">
        <div>
          <span className="eyebrow">INFERENCE WORKSPACE</span>
          <h2>{session.user.display_name || session.user.username}，欢迎回来</h2>
          <p>从模型接入到每一次调用，让运行状态一目了然。</p>
          <span className="overview-address">
            <ShieldCheck size={14} />
            {window.location.host}
          </span>
        </div>
        <a className="button button--light" href={pageHref('backends')}>
          <Server size={17} />
          管理后端
          <ArrowUpRight size={17} />
        </a>
      </section>

      <div className="overview-toolbar">
        <div>
          <span className="overview-live" />
          运行快照 <small>每 30 秒更新 · 用量为最近 24 小时</small>
        </div>
        <button
          className="button button--secondary"
          disabled={pending}
          onClick={() => setRefresh((value) => value + 1)}
        >
          <RefreshCw size={15} className={pending ? 'spin' : ''} />
          {pending ? '读取中…' : '刷新总览'}
        </button>
      </div>
      {error && (
        <div className="overview-error" role="alert">
          <Bell size={18} />
          <div>
            <strong>部分数据暂不可用</strong>
            <p>
              {error}{' '}
              {report || pressure
                ? '已保留上次数据；这些数值可能已过期。'
                : '未知指标以 — 显示，请稍后刷新。'}
            </p>
          </div>
        </div>
      )}
      <section className="metric-grid overview-metrics" aria-label="关键指标" aria-busy={pending}>
        {metrics.map(({ label, value, detail, icon: Icon, tone }) => (
          <article className="metric-card" key={label}>
            <div className="metric-card__copy">
              <span>{label}</span>
              <strong>{value}</strong>
              <small>{detail}</small>
            </div>
            <span className={`metric-card__icon metric-card__icon--${tone}`}>
              <Icon size={19} />
            </span>
          </article>
        ))}
      </section>

      <div className="overview-columns">
        <section className="panel overview-usage">
          <div className="panel__heading">
            <div>
              <span className="eyebrow">TOKEN USAGE</span>
              <h2>看清用量，掌握运行质量</h2>
            </div>
            <a className="text-button" href={pageHref('usage')}>
              用量分析 <ArrowRight size={15} />
            </a>
          </div>
          <div className="overview-token-total">
            <strong>{number(usage?.total_tokens)}</strong>
            <span>tokens / 最近 24 小时</span>
          </div>
          <div className="overview-token-split">
            <div>
              <ArrowDownLeft size={18} />
              <span>输入 Token</span>
              <strong>{number(usage?.input_tokens)}</strong>
            </div>
            <div>
              <ArrowUpRight size={18} />
              <span>输出 Token</span>
              <strong>{number(usage?.output_tokens)}</strong>
            </div>
          </div>
          {usage?.requests === 0 && (
            <p className="overview-empty">
              还没有推理请求。完成右侧接入步骤后，用量将在这里自动更新。
            </p>
          )}
          <dl className="overview-quality">
            <div>
              <dt>已结束请求成功率</dt>
              <dd>{success}</dd>
            </div>
            <div>
              <dt>用量计量覆盖率</dt>
              <dd>{coverage}</dd>
            </div>
            <div>
              <dt>平均首 Token 延迟</dt>
              <dd>
                {usage?.average_ttft_us == null
                  ? '—'
                  : `${(usage.average_ttft_us / 1000).toFixed(0)} ms`}
              </dd>
            </div>
          </dl>
          <p className="overview-footnote">
            未收到完整 usage 的请求不作为零用量；没有观测值的指标显示 —。
          </p>
        </section>

        <section className="panel overview-checklist">
          <div className="panel__heading">
            <div>
              <span className="eyebrow">GET CONNECTED</span>
              <h2>接入工作流</h2>
            </div>
            <span className="stage-badge">
              {report ? `${steps.filter((step) => step.done).length} / 3` : '— / 3'}
            </span>
          </div>
          <div className="overview-steps">
            {steps.map((step, index) => (
              <a href={step.href} key={step.label}>
                <span className={`overview-step ${step.done ? 'overview-step--done' : ''}`}>
                  {step.done ? <Check size={16} /> : index + 1}
                </span>
                <div>
                  <strong>{step.label}</strong>
                  <small>{step.detail}</small>
                </div>
                <ArrowRight size={16} />
              </a>
            ))}
          </div>
          <p className="overview-footnote">
            清单确认资源已配置；模型权限和目标可用性请在对应页面检查。
          </p>
        </section>
      </div>

      <section className="overview-actions" aria-label="运营快捷入口">
        <a href={pageHref('alerts')}>
          <span className="overview-action-icon">
            <Bell size={21} />
          </span>
          <div>
            <strong>
              {report
                ? report.unresolved_incidents
                  ? `${report.unresolved_incidents} 个待处理告警`
                  : '当前没有未解决告警'
                : '告警状态待确认'}
            </strong>
            <small>查看故障、恢复与邮件投递</small>
          </div>
          <ArrowUpRight size={18} />
        </a>
        <a href={pageHref('keys')}>
          <span className="overview-action-icon">
            <KeyRound size={21} />
          </span>
          <div>
            <strong>管理访问权限</strong>
            <small>查看密钥、模型权限与使用限额</small>
          </div>
          <ArrowUpRight size={18} />
        </a>
        <a href={pageHref('billing')}>
          <span className="overview-action-icon">
            <Activity size={21} />
          </span>
          <div>
            <strong>核对用量与账单</strong>
            <small>按输入 / 输出 Token 独立定价</small>
          </div>
          <ArrowUpRight size={18} />
        </a>
      </section>
      <div className="overview-snapshot-times">
        <span>
          资源与用量更新：
          {report ? new Date(report.generated_at).toLocaleTimeString('zh-CN') : '尚未获取'}
        </span>
        <span>
          队列更新：
          {pressure ? new Date(pressure.generated_at).toLocaleTimeString('zh-CN') : '尚未获取'}
        </span>
      </div>
    </div>
  );
}
