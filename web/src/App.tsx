import {
  Activity,
  AlertTriangle,
  ArrowRight,
  BarChart3,
  Bell,
  Check,
  ChevronRight,
  CircleDollarSign,
  ClipboardList,
  Clock3,
  CloudCog,
  Command,
  Cpu,
  Database,
  Gauge,
  KeyRound,
  Layers3,
  Menu,
  RefreshCw,
  Route,
  Server,
  Settings,
  ShieldCheck,
  Sparkles,
  TerminalSquare,
  UserRoundCog,
  Waypoints,
  X,
  Zap,
  type LucideIcon,
} from 'lucide-react';
import { useCallback, useEffect, useMemo, useState } from 'react';
import { pageHref, resolvePage, type PageId } from './navigation';

type NavItem = {
  id: PageId;
  label: string;
  icon: LucideIcon;
  phase?: number;
};

type HealthState = 'checking' | 'reachable' | 'unreachable';

const primaryNavigation: NavItem[] = [
  { id: 'overview', label: '运行总览', icon: Gauge },
  { id: 'backends', label: '后端服务', icon: Server, phase: 2 },
  { id: 'models', label: '模型与路由', icon: Route, phase: 2 },
  { id: 'keys', label: 'API Keys', icon: KeyRound, phase: 3 },
];

const operationNavigation: NavItem[] = [
  { id: 'usage', label: '用量分析', icon: BarChart3, phase: 5 },
  { id: 'billing', label: '计费与账单', icon: CircleDollarSign, phase: 7 },
  { id: 'alerts', label: '告警中心', icon: Bell, phase: 7 },
  { id: 'audit', label: '审计日志', icon: ClipboardList, phase: 1 },
];

const pageMeta: Record<
  Exclude<PageId, 'overview' | 'setup'>,
  {
    title: string;
    eyebrow: string;
    description: string;
    phase: number;
    icon: LucideIcon;
    items: string[];
  }
> = {
  backends: {
    title: '后端服务',
    eyebrow: '资源目录',
    description: '登记 llama.cpp、vLLM 与通用 OpenAI-compatible 服务，统一查看健康与压力。',
    phase: 2,
    icon: Server,
    items: ['安全连接测试', '自动发现物理模型', '健康状态与熔断记录'],
  },
  models: {
    title: '模型与路由',
    eyebrow: '流量控制',
    description: '把物理模型编排为稳定的逻辑模型，并通过声明式规则解释每一次路由选择。',
    phase: 2,
    icon: Route,
    items: ['逻辑模型映射', '能力矩阵与证据', '路由规则试算'],
  },
  keys: {
    title: 'API Keys',
    eyebrow: '访问控制',
    description: '创建可撤销凭据，为每个调用方配置模型权限、优先级和使用限额。',
    phase: 3,
    icon: KeyRound,
    items: ['密钥仅显示一次', '模型与端点 ACL', '0–10 优先级和额度'],
  },
  usage: {
    title: '用量分析',
    eyebrow: '可观测性',
    description: '按 Key、逻辑模型与物理后端查看 Token、TTFT 和生成速度。',
    phase: 5,
    icon: BarChart3,
    items: ['输入与输出 Token', '多时间窗口聚合', '精确值与估算值标记'],
  },
  billing: {
    title: '计费与账单',
    eyebrow: '成本治理',
    description: '设置版本化输入输出价格，监控额度并生成可追溯的内部账单。',
    phase: 7,
    icon: CircleDollarSign,
    items: ['按模型独立定价', '不可变费率快照', 'Web / CSV 账单'],
  },
  alerts: {
    title: '告警中心',
    eyebrow: '事件响应',
    description: '集中查看后端故障、恢复和额度事件，并管理邮件投递状态。',
    phase: 7,
    icon: Bell,
    items: ['事件聚合与去重', '持续时间和冷却', 'SMTP 投递记录'],
  },
  audit: {
    title: '审计日志',
    eyebrow: '安全审计',
    description: '追踪管理员配置变更和敏感操作，默认不记录 Prompt、响应或完整凭据。',
    phase: 1,
    icon: ClipboardList,
    items: ['追加式事件记录', '敏感字段脱敏', '按操作者和资源筛选'],
  },
  settings: {
    title: '系统设置',
    eyebrow: '控制平面',
    description: '管理监听器、安全边界、数据保留和运行参数。',
    phase: 1,
    icon: Settings,
    items: ['监听端口与代理信任', '会话与安全策略', '备份和数据保留'],
  },
};

function currentPageFromLocation(): PageId {
  if (typeof window === 'undefined') return 'overview';
  return resolvePage(window.location.hash);
}

function useHashPage(): PageId {
  const [page, setPage] = useState<PageId>(currentPageFromLocation);

  useEffect(() => {
    const updatePage = () => setPage(currentPageFromLocation());
    window.addEventListener('hashchange', updatePage);
    return () => window.removeEventListener('hashchange', updatePage);
  }, []);

  return page;
}

function useGatewayHealth() {
  const [health, setHealth] = useState<HealthState>('checking');
  const [checkedAt, setCheckedAt] = useState<Date | null>(null);

  const check = useCallback(async () => {
    setHealth('checking');
    const controller = new AbortController();
    const timeout = window.setTimeout(() => controller.abort(), 4000);

    try {
      const response = await fetch('/healthz', {
        method: 'GET',
        headers: { Accept: 'application/json, text/plain' },
        cache: 'no-store',
        signal: controller.signal,
      });
      setHealth(response.ok ? 'reachable' : 'unreachable');
    } catch {
      setHealth('unreachable');
    } finally {
      window.clearTimeout(timeout);
      setCheckedAt(new Date());
    }
  }, []);

  useEffect(() => {
    void check();
  }, [check]);

  return { health, checkedAt, check };
}

function StatusDot({ state }: { state: HealthState }) {
  return <span className={`status-dot status-dot--${state}`} aria-hidden="true" />;
}

function NavigationGroup({
  title,
  items,
  activePage,
  onNavigate,
}: {
  title: string;
  items: NavItem[];
  activePage: PageId;
  onNavigate: () => void;
}) {
  return (
    <div className="nav-group">
      <p className="nav-group__label">{title}</p>
      <nav aria-label={title}>
        {items.map(({ id, label, icon: Icon, phase }) => (
          <a
            className={`nav-link ${activePage === id ? 'nav-link--active' : ''}`}
            href={pageHref(id)}
            key={id}
            onClick={onNavigate}
            aria-current={activePage === id ? 'page' : undefined}
          >
            <Icon size={18} strokeWidth={1.8} aria-hidden="true" />
            <span>{label}</span>
            {phase !== undefined && <span className="nav-link__phase">P{phase}</span>}
          </a>
        ))}
      </nav>
    </div>
  );
}

function Sidebar({
  activePage,
  open,
  onClose,
  health,
}: {
  activePage: PageId;
  open: boolean;
  onClose: () => void;
  health: HealthState;
}) {
  return (
    <>
      <button
        className={`nav-scrim ${open ? 'nav-scrim--visible' : ''}`}
        onClick={onClose}
        aria-label="关闭导航"
        tabIndex={open ? 0 : -1}
      />
      <aside className={`sidebar ${open ? 'sidebar--open' : ''}`} aria-label="主导航">
        <div className="brand-row">
          <a
            className="brand"
            href={pageHref('overview')}
            onClick={onClose}
            aria-label="TokenManager 首页"
          >
            <span className="brand__mark" aria-hidden="true">
              T
            </span>
            <span>
              <strong>TokenManager</strong>
              <small>Inference control plane</small>
            </span>
          </a>
          <button className="icon-button sidebar__close" onClick={onClose} aria-label="关闭导航">
            <X size={20} />
          </button>
        </div>

        <div className="environment-card">
          <div className="environment-card__icon">
            <Command size={18} />
          </div>
          <div>
            <span>本机控制平面</span>
            <small>
              <StatusDot state={health} />
              {health === 'checking'
                ? '正在探测'
                : health === 'reachable'
                  ? '服务可达'
                  : '尚未连接'}
            </small>
          </div>
          <ChevronRight size={16} aria-hidden="true" />
        </div>

        <div className="sidebar__scroll">
          <NavigationGroup
            title="工作台"
            items={primaryNavigation}
            activePage={activePage}
            onNavigate={onClose}
          />
          <NavigationGroup
            title="运营"
            items={operationNavigation}
            activePage={activePage}
            onNavigate={onClose}
          />
        </div>

        <div className="sidebar__footer">
          <a
            className={`nav-link ${activePage === 'settings' ? 'nav-link--active' : ''}`}
            href={pageHref('settings')}
            onClick={onClose}
            aria-current={activePage === 'settings' ? 'page' : undefined}
          >
            <Settings size={18} strokeWidth={1.8} />
            <span>系统设置</span>
            <span className="nav-link__phase">P1</span>
          </a>
          <div className="release-card">
            <div className="release-card__topline">
              <span>构建进度</span>
              <strong>阶段 0 / 8</strong>
            </div>
            <div className="release-card__track" aria-label="阶段 0，共 8 个阶段">
              <span />
            </div>
            <small>工程骨架与风险验证</small>
          </div>
        </div>
      </aside>
    </>
  );
}

function Header({
  page,
  health,
  checkedAt,
  onRefresh,
  onOpenNav,
}: {
  page: PageId;
  health: HealthState;
  checkedAt: Date | null;
  onRefresh: () => void;
  onOpenNav: () => void;
}) {
  const title =
    page === 'overview' ? '运行总览' : page === 'setup' ? '首次初始化' : pageMeta[page].title;

  return (
    <header className="topbar">
      <div className="topbar__title">
        <button className="icon-button menu-button" onClick={onOpenNav} aria-label="打开导航">
          <Menu size={21} />
        </button>
        <div>
          <span>TokenManager</span>
          <h1>{title}</h1>
        </div>
      </div>
      <div className="topbar__actions">
        <button
          className="health-pill"
          type="button"
          onClick={onRefresh}
          title={checkedAt ? `上次检查：${checkedAt.toLocaleTimeString('zh-CN')}` : '检查服务状态'}
        >
          <StatusDot state={health} />
          <span>
            {health === 'checking' ? '检查中' : health === 'reachable' ? '网关正常' : '网关未连接'}
          </span>
          <RefreshCw className={health === 'checking' ? 'spin' : ''} size={15} aria-hidden="true" />
        </button>
        <a className="button button--primary topbar__primary" href={pageHref('setup')}>
          <UserRoundCog size={17} />
          设置管理员
        </a>
      </div>
    </header>
  );
}

const metrics = [
  { label: '可用后端', value: '—', suffix: '等待接入', icon: Server, tone: 'green' },
  { label: '逻辑模型', value: '—', suffix: '等待映射', icon: Layers3, tone: 'blue' },
  { label: '队列请求', value: '—', suffix: '调度器未启用', icon: Clock3, tone: 'amber' },
  { label: '今日 Token', value: '—', suffix: '尚无计量数据', icon: Zap, tone: 'violet' },
] as const;

function MetricGrid() {
  return (
    <section className="metric-grid" aria-label="关键指标">
      {metrics.map(({ label, value, suffix, icon: Icon, tone }) => (
        <article className="metric-card" key={label}>
          <div className={`metric-card__icon metric-card__icon--${tone}`}>
            <Icon size={19} strokeWidth={1.8} aria-hidden="true" />
          </div>
          <div className="metric-card__copy">
            <span>{label}</span>
            <strong>{value}</strong>
            <small>{suffix}</small>
          </div>
        </article>
      ))}
    </section>
  );
}

function FlowNode({
  icon: Icon,
  title,
  detail,
}: {
  icon: LucideIcon;
  title: string;
  detail: string;
}) {
  return (
    <div className="flow-node">
      <span className="flow-node__icon">
        <Icon size={20} strokeWidth={1.7} />
      </span>
      <span>
        <strong>{title}</strong>
        <small>{detail}</small>
      </span>
    </div>
  );
}

function TrafficFlow() {
  return (
    <section className="panel traffic-panel">
      <div className="panel__heading">
        <div>
          <span className="eyebrow">请求路径</span>
          <h2>一个入口，统一治理多种推理后端</h2>
        </div>
        <span className="stage-badge">目标架构 · 规划</span>
      </div>
      <div className="traffic-flow" aria-label="客户端经过 TokenManager 连接模型后端">
        <div className="flow-column">
          <p>调用方</p>
          <FlowNode icon={TerminalSquare} title="OpenAI clients" detail="Bearer API Key" />
          <FlowNode icon={Sparkles} title="Claude clients" detail="x-api-key" />
        </div>
        <div className="flow-bridge" aria-hidden="true">
          <span />
          <ArrowRight size={18} />
        </div>
        <div className="flow-column flow-column--core">
          <p>控制平面</p>
          <FlowNode icon={Waypoints} title="TokenManager" detail="鉴权 · 队列 · 路由" />
          <div className="core-tags">
            <span>OpenAI :9091</span>
            <span>Claude :9092</span>
          </div>
        </div>
        <div className="flow-bridge" aria-hidden="true">
          <span />
          <ArrowRight size={18} />
        </div>
        <div className="flow-column">
          <p>推理服务</p>
          <FlowNode icon={Cpu} title="llama.cpp" detail="本机或内网" />
          <FlowNode icon={CloudCog} title="vLLM" detail="本机或内网" />
        </div>
      </div>
    </section>
  );
}

const readinessItems = [
  { label: '管理控制台', detail: 'React 管理面骨架', state: 'done' },
  { label: 'Owner 管理员', detail: '一次性 setup token', state: 'next' },
  { label: '推理后端', detail: 'llama.cpp / vLLM', state: 'pending' },
  { label: '对外 API', detail: 'OpenAI / Claude', state: 'pending' },
] as const;

function ReadinessPanel() {
  return (
    <section className="panel readiness-panel" id="getting-started">
      <div className="panel__heading">
        <div>
          <span className="eyebrow">上线清单</span>
          <h2>从安全初始化开始</h2>
        </div>
        <span className="progress-value">1 / 4</span>
      </div>
      <div className="progress-track progress-track--wide" aria-hidden="true">
        <span />
      </div>
      <div className="readiness-list">
        {readinessItems.map((item, index) => (
          <div className={`readiness-item readiness-item--${item.state}`} key={item.label}>
            <span className="readiness-item__marker">
              {item.state === 'done' ? <Check size={15} /> : index + 1}
            </span>
            <span>
              <strong>{item.label}</strong>
              <small>{item.detail}</small>
            </span>
            <span className="readiness-item__status">
              {item.state === 'done' ? '已就绪' : item.state === 'next' ? '下一步' : '等待'}
            </span>
          </div>
        ))}
      </div>
      <a className="button button--secondary button--full" href={pageHref('setup')}>
        查看初始化说明
        <ArrowRight size={17} />
      </a>
    </section>
  );
}

function EmptyEvents() {
  return (
    <section className="panel events-panel">
      <div className="panel__heading">
        <div>
          <span className="eyebrow">最近事件</span>
          <h2>运行动态</h2>
        </div>
        <button className="text-button" type="button" disabled>
          查看全部
        </button>
      </div>
      <div className="empty-state">
        <span className="empty-state__icon">
          <Activity size={22} />
        </span>
        <strong>等待第一条运行事件</strong>
        <p>完成管理员初始化并接入后端后，健康变化、路由和告警会出现在这里。</p>
      </div>
    </section>
  );
}

function OverviewPage({ health }: { health: HealthState }) {
  return (
    <div className="page page--overview">
      <section className="hero">
        <div className="hero__content">
          <span className="hero__eyebrow">
            <span className="hero__eyebrow-mark" />
            本地优先的模型控制平面
          </span>
          <h2>
            把本地推理服务，
            <span>变成可治理的模型入口。</span>
          </h2>
          <p>
            统一接管 llama.cpp 与 vLLM，通过一个管理面完成模型发现、智能路由、访问控制和用量追踪。
          </p>
          <div className="hero__actions">
            <a className="button button--light" href={pageHref('setup')}>
              <ShieldCheck size={18} />
              开始安全初始化
            </a>
            <a className="button button--ghost" href="#getting-started">
              查看接入清单
            </a>
          </div>
        </div>
        <div className="hero__status" aria-label="部署状态">
          <div className="hero__status-topline">
            <span>CONTROL PLANE</span>
            <span className={`live-chip live-chip--${health}`}>
              <StatusDot state={health} />
              {health === 'reachable' ? 'ONLINE' : health === 'checking' ? 'CHECKING' : 'LOCAL'}
            </span>
          </div>
          <div className="port-display">
            <span className="port-display__prompt">admin@local</span>
            <strong>:9090</strong>
          </div>
          <div className="hero__status-grid">
            <div>
              <span>管理域</span>
              <strong>127.0.0.1</strong>
            </div>
            <div>
              <span>当前阶段</span>
              <strong>Bootstrap</strong>
            </div>
          </div>
          <div className="signal-lines" aria-hidden="true">
            <i />
            <i />
            <i />
            <i />
            <i />
            <i />
            <i />
            <i />
            <i />
            <i />
            <i />
            <i />
          </div>
        </div>
      </section>

      <div className="notice" role="status">
        <span className="notice__icon">
          <AlertTriangle size={18} />
        </span>
        <div>
          <strong>系统尚未初始化</strong>
          <p>
            当前处于工程骨架阶段。Owner 创建与安全登录将在阶段 1 接入，现阶段不会接受管理员凭据。
          </p>
        </div>
        <a href={pageHref('setup')}>
          了解初始化流程
          <ArrowRight size={15} />
        </a>
      </div>

      <MetricGrid />
      <TrafficFlow />
      <div className="bottom-grid">
        <ReadinessPanel />
        <EmptyEvents />
      </div>
    </div>
  );
}

function SetupPage() {
  return (
    <div className="page page--setup">
      <section className="setup-intro">
        <div>
          <span className="eyebrow">首次运行 · 规划</span>
          <h2>创建系统唯一的初始 Owner</h2>
          <p>
            TokenManager 不提供默认账户。正式初始化将要求本机生成的一次性 setup
            token，并在成功后永久关闭初始化入口。
          </p>
        </div>
        <span className="stage-badge stage-badge--accent">阶段 1 接入</span>
      </section>

      <div className="setup-grid">
        <section className="panel setup-steps">
          <div className="panel__heading">
            <div>
              <span className="eyebrow">初始化流程</span>
              <h2>三步建立管理边界</h2>
            </div>
          </div>
          <ol>
            <li>
              <span>01</span>
              <div>
                <strong>读取一次性令牌</strong>
                <p>令牌仅保存在部署主机的受限文件中，不通过管理页面或日志展示。</p>
              </div>
            </li>
            <li>
              <span>02</span>
              <div>
                <strong>创建 Owner 账户</strong>
                <p>提交管理员名称与高强度密码；服务端使用 Argon2id 存储摘要。</p>
              </div>
            </li>
            <li>
              <span>03</span>
              <div>
                <strong>关闭初始化入口</strong>
                <p>并发请求只能成功一次，创建完成后令牌立即失效并进入 ACTIVE 状态。</p>
              </div>
            </li>
          </ol>
          <button className="button button--primary button--full" type="button" disabled>
            安全初始化尚未开放 · 阶段 1
          </button>
          <p className="form-note">此页面当前仅说明规划，不会采集、缓存或提交任何凭据。</p>
        </section>

        <aside className="panel security-panel">
          <span className="security-panel__icon">
            <ShieldCheck size={27} />
          </span>
          <span className="eyebrow">安全默认值</span>
          <h2>先建立边界，再接入模型</h2>
          <ul>
            <li>
              <Check size={16} />
              管理面默认仅监听 127.0.0.1
            </li>
            <li>
              <Check size={16} />
              管理 Cookie 与推理 API Key 完全隔离
            </li>
            <li>
              <Check size={16} />
              默认不记录 Prompt 和响应正文
            </li>
            <li>
              <Check size={16} />
              日志不包含完整凭据与敏感字段
            </li>
          </ul>
          <a className="back-link" href={pageHref('overview')}>
            返回运行总览
            <ArrowRight size={16} />
          </a>
        </aside>
      </div>
    </div>
  );
}

function PlannedPage({ page }: { page: Exclude<PageId, 'overview' | 'setup'> }) {
  const meta = pageMeta[page];
  const Icon = meta.icon;

  return (
    <div className="page page--planned">
      <section className="planned-hero">
        <span className="planned-hero__icon">
          <Icon size={28} strokeWidth={1.6} />
        </span>
        <span className="eyebrow">{meta.eyebrow}</span>
        <h2>{meta.title}</h2>
        <p>{meta.description}</p>
        <span className="stage-badge stage-badge--accent">规划 · 阶段 {meta.phase}</span>
      </section>
      <section className="panel planned-capabilities">
        <div className="panel__heading">
          <div>
            <span className="eyebrow">能力范围</span>
            <h2>此模块将包含</h2>
          </div>
        </div>
        <div className="capability-grid">
          {meta.items.map((item, index) => (
            <div key={item}>
              <span>0{index + 1}</span>
              <strong>{item}</strong>
              <small>后续阶段实现并提供验收证据</small>
            </div>
          ))}
        </div>
        <a className="back-link" href={pageHref('overview')}>
          返回运行总览
          <ArrowRight size={16} />
        </a>
      </section>
    </div>
  );
}

function PageContent({ page, health }: { page: PageId; health: HealthState }) {
  if (page === 'overview') return <OverviewPage health={health} />;
  if (page === 'setup') return <SetupPage />;
  return <PlannedPage page={page} />;
}

export default function App() {
  const page = useHashPage();
  const [mobileNavOpen, setMobileNavOpen] = useState(false);
  const { health, checkedAt, check } = useGatewayHealth();

  useEffect(() => {
    setMobileNavOpen(false);
  }, [page]);

  useEffect(() => {
    if (!mobileNavOpen) return undefined;
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key === 'Escape') setMobileNavOpen(false);
    };
    document.addEventListener('keydown', closeOnEscape);
    return () => document.removeEventListener('keydown', closeOnEscape);
  }, [mobileNavOpen]);

  const pageLabel = useMemo(() => {
    if (page === 'overview') return '运行总览';
    if (page === 'setup') return '首次初始化';
    return pageMeta[page].title;
  }, [page]);

  return (
    <div className="app-shell">
      <a className="skip-link" href="#main-content">
        跳到主要内容
      </a>
      <Sidebar
        activePage={page}
        open={mobileNavOpen}
        onClose={() => setMobileNavOpen(false)}
        health={health}
      />
      <div className="app-main">
        <Header
          page={page}
          health={health}
          checkedAt={checkedAt}
          onRefresh={() => void check()}
          onOpenNav={() => setMobileNavOpen(true)}
        />
        <main id="main-content" aria-label={pageLabel}>
          <PageContent page={page} health={health} />
        </main>
        <footer className="app-footer">
          <span>TokenManager · Local inference gateway</span>
          <span>
            <Database size={14} /> SQLite WAL · 单实例规划
          </span>
        </footer>
      </div>
    </div>
  );
}
