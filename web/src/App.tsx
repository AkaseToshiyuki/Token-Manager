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
  LogIn,
  LogOut,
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
import {
  type FormEvent,
  type ReactNode,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from 'react';
import {
  AdminApiError,
  type AuthSession,
  adminErrorMessage,
  getAdminSession,
  getSetupStatus,
  loginAdmin,
  logoutAdmin,
  setupAdmin,
} from './adminApi';
import BackendsPage from './BackendsPage';
import APIKeysPage from './APIKeysPage';
import ModelsPage from './ModelsPage';
import UsagePage from './UsagePage';
import BillingPage from './BillingPage';
import AlertsPage from './AlertsPage';
import { pageHref, resolvePage, type PageId } from './navigation';

type NavItem = {
  id: PageId;
  label: string;
  icon: LucideIcon;
  phase?: number;
};

type HealthState = 'checking' | 'reachable' | 'unreachable';

type AuthState =
  | { status: 'loading' }
  | { status: 'error'; message: string }
  | { status: 'setup' }
  | { status: 'anonymous'; notice?: string }
  | { status: 'authenticated'; session: AuthSession; notice?: string };

type DashboardPage = Exclude<PageId, 'overview' | 'setup' | 'login'>;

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
  DashboardPage,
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
    items: ['Owner 显式按需查看', '模型与端点 ACL', '0–10 优先级和额度'],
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

function replacePage(page: PageId) {
  if (typeof window === 'undefined') return;
  const nextHash = pageHref(page);
  if (window.location.hash === nextHash) return;
  window.history.replaceState(null, '', nextHash);
  window.dispatchEvent(new Event('hashchange'));
}

function useGatewayHealth(enabled: boolean) {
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
    if (!enabled) return;
    void check();
  }, [check, enabled]);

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
              <strong>阶段 2 / 8</strong>
            </div>
            <div className="release-card__track" aria-label="阶段 2，共 8 个阶段">
              <span />
            </div>
            <small>后端目录与监测已接通</small>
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
  session,
  onLogout,
  logoutPending,
}: {
  page: PageId;
  health: HealthState;
  checkedAt: Date | null;
  onRefresh: () => void;
  onOpenNav: () => void;
  session: AuthSession;
  onLogout: () => void;
  logoutPending: boolean;
}) {
  const title =
    page === 'overview'
      ? '运行总览'
      : page === 'setup'
        ? '首次初始化'
        : page === 'login'
          ? '管理员登录'
          : pageMeta[page].title;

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
        <div className="account-chip" aria-label="当前管理员">
          <span>{session.user.display_name || session.user.username}</span>
          <small>{session.user.role === 'owner' ? 'Owner' : session.user.role}</small>
        </div>
        <button
          className="button button--secondary topbar__logout"
          type="button"
          onClick={onLogout}
          disabled={logoutPending}
        >
          <LogOut size={16} aria-hidden="true" />
          {logoutPending ? '退出中…' : '退出'}
        </button>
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
  { label: 'Owner 管理员', detail: '账户与安全会话', state: 'done' },
  { label: '推理后端', detail: '目录、发现与主动健康', state: 'done' },
  { label: '对外 API', detail: 'OpenAI / Claude', state: 'next' },
] as const;

function ReadinessPanel() {
  return (
    <section className="panel readiness-panel" id="getting-started">
      <div className="panel__heading">
        <div>
          <span className="eyebrow">上线清单</span>
          <h2>准备开放推理 API</h2>
        </div>
        <span className="progress-value">3 / 4</span>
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
      <a className="button button--secondary button--full" href={pageHref('backends')}>
        管理推理后端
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
        <p>接入推理后端后，健康变化、路由和告警会出现在这里。</p>
      </div>
    </section>
  );
}

function OverviewPage({ health, session }: { health: HealthState; session: AuthSession }) {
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
            <a className="button button--light" href={pageHref('backends')}>
              <Server size={18} />
              查看后端接入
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
              <strong>Backend ready</strong>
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
        <span className="notice__icon notice__icon--success">
          <ShieldCheck size={18} />
        </span>
        <div>
          <strong>后端控制平面已就绪</strong>
          <p>
            {session.user.display_name || session.user.username}{' '}
            已通过安全会话登录。现在可以接入并监测本地或内网推理后端。
          </p>
        </div>
        <a href={pageHref('backends')}>
          管理后端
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

function AuthBrand() {
  return (
    <div className="auth-brand" aria-label="TokenManager">
      <span className="brand__mark" aria-hidden="true">
        T
      </span>
      <span>
        <strong>TokenManager</strong>
        <small>Inference control plane</small>
      </span>
    </div>
  );
}

function AuthFrame({ children }: { children: ReactNode }) {
  return (
    <div className="auth-shell">
      <a className="skip-link" href="#main-content">
        跳到主要内容
      </a>
      <header className="auth-shell__header">
        <AuthBrand />
        <span>本机管理面 · :9090</span>
      </header>
      <main id="main-content" className="auth-shell__main">
        {children}
      </main>
      <footer className="auth-shell__footer">
        管理会话与推理 API Key 相互隔离 · 不在 localStorage 保存密码或令牌
      </footer>
    </div>
  );
}

function FormAlert({ message }: { message: string }) {
  const alertRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    alertRef.current?.focus();
  }, [message]);

  return (
    <div className="form-alert" role="alert" ref={alertRef} tabIndex={-1}>
      <AlertTriangle size={18} aria-hidden="true" />
      <span>{message}</span>
    </div>
  );
}

function SetupPage({
  onComplete,
  onRecheck,
}: {
  onComplete: (session: AuthSession) => void;
  onRecheck: () => void;
}) {
  const [setupToken, setSetupToken] = useState('');
  const [username, setUsername] = useState('');
  const [displayName, setDisplayName] = useState('');
  const [password, setPassword] = useState('');
  const [passwordConfirmation, setPasswordConfirmation] = useState('');
  const [pending, setPending] = useState(false);
  const [error, setError] = useState('');

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    setError('');

    if (!setupToken.trim() || !username.trim() || !displayName.trim() || !password) {
      setError('请填写所有必填项。');
      return;
    }
    if (password.length < 12) {
      setError('Owner 密码至少需要 12 个字符。');
      return;
    }
    if (password !== passwordConfirmation) {
      setError('两次输入的密码不一致。');
      return;
    }

    setPending(true);
    try {
      const session = await setupAdmin({
        setup_token: setupToken.trim(),
        username: username.trim(),
        display_name: displayName.trim(),
        password,
      });
      setSetupToken('');
      setPassword('');
      setPasswordConfirmation('');
      onComplete(session);
    } catch (cause) {
      setError(adminErrorMessage(cause));
    } finally {
      setPending(false);
    }
  };

  return (
    <AuthFrame>
      <div className="auth-layout auth-layout--wide">
        <section className="auth-copy" aria-labelledby="setup-title">
          <span className="auth-copy__icon">
            <UserRoundCog size={29} aria-hidden="true" />
          </span>
          <span className="eyebrow">首次安全初始化</span>
          <h1 id="setup-title">创建系统唯一的初始 Owner</h1>
          <p>
            TokenManager 不提供默认账户。输入部署时生成的一次性 setup
            token，成功后初始化入口会永久关闭。
          </p>
          <ul className="security-list">
            <li>
              <Check size={16} aria-hidden="true" /> 密码使用 Argon2id 摘要保存
            </li>
            <li>
              <Check size={16} aria-hidden="true" /> 管理会话使用 HttpOnly Cookie
            </li>
            <li>
              <Check size={16} aria-hidden="true" /> 不记录密码或 setup token
            </li>
          </ul>
        </section>

        <section className="panel auth-card" aria-label="Owner 初始化表单">
          <div className="auth-card__heading">
            <span className="eyebrow">Owner 账户</span>
            <h2>建立管理边界</h2>
            <p>所有字段仅提交给当前地址下的 TokenManager 管理 API。</p>
          </div>
          {error && <FormAlert message={error} />}
          <form className="auth-form" onSubmit={(event) => void submit(event)} noValidate>
            <div className="form-field">
              <label htmlFor="setup-token">一次性 setup token</label>
              <input
                id="setup-token"
                name="setup_token"
                type="password"
                autoComplete="off"
                spellCheck={false}
                value={setupToken}
                onChange={(event) => setSetupToken(event.target.value)}
                disabled={pending}
                required
                aria-describedby="setup-token-help"
              />
              <small id="setup-token-help">从部署终端或权限为 0600 的 token 文件中获取。</small>
            </div>
            <div className="form-row">
              <div className="form-field">
                <label htmlFor="setup-username">用户名</label>
                <input
                  id="setup-username"
                  name="username"
                  autoComplete="username"
                  value={username}
                  onChange={(event) => setUsername(event.target.value)}
                  disabled={pending}
                  required
                />
              </div>
              <div className="form-field">
                <label htmlFor="setup-display-name">显示名称</label>
                <input
                  id="setup-display-name"
                  name="display_name"
                  autoComplete="name"
                  value={displayName}
                  onChange={(event) => setDisplayName(event.target.value)}
                  disabled={pending}
                  required
                />
              </div>
            </div>
            <div className="form-field">
              <label htmlFor="setup-password">密码</label>
              <input
                id="setup-password"
                name="password"
                type="password"
                autoComplete="new-password"
                value={password}
                onChange={(event) => setPassword(event.target.value)}
                disabled={pending}
                required
                minLength={12}
                aria-describedby="setup-password-help"
              />
              <small id="setup-password-help">至少 12 个字符，建议使用密码管理器生成。</small>
            </div>
            <div className="form-field">
              <label htmlFor="setup-password-confirmation">确认密码</label>
              <input
                id="setup-password-confirmation"
                name="password_confirmation"
                type="password"
                autoComplete="new-password"
                value={passwordConfirmation}
                onChange={(event) => setPasswordConfirmation(event.target.value)}
                disabled={pending}
                required
              />
            </div>
            <button
              className="button button--primary button--full"
              type="submit"
              disabled={pending}
            >
              <ShieldCheck size={17} aria-hidden="true" />
              {pending ? '正在安全初始化…' : '创建 Owner 并进入控制台'}
            </button>
          </form>
          <button className="text-button auth-card__recheck" type="button" onClick={onRecheck}>
            其他管理员已完成设置？重新检测状态
          </button>
        </section>
      </div>
    </AuthFrame>
  );
}

function LoginPage({
  notice,
  onComplete,
}: {
  notice?: string;
  onComplete: (session: AuthSession) => void;
}) {
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [pending, setPending] = useState(false);
  const [error, setError] = useState('');

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    setError('');
    if (!username.trim() || !password) {
      setError('请输入用户名和密码。');
      return;
    }

    setPending(true);
    try {
      const session = await loginAdmin({ username: username.trim(), password });
      setPassword('');
      onComplete(session);
    } catch (cause) {
      setPassword('');
      setError(adminErrorMessage(cause));
    } finally {
      setPending(false);
    }
  };

  return (
    <AuthFrame>
      <div className="auth-layout">
        <section className="auth-copy" aria-labelledby="login-title">
          <span className="auth-copy__icon">
            <LogIn size={29} aria-hidden="true" />
          </span>
          <span className="eyebrow">管理控制台</span>
          <h1 id="login-title">登录 TokenManager</h1>
          <p>使用 Owner 管理员账户进入控制平面。推理 API Key 不能用于此处登录。</p>
          <div className="auth-boundary">
            <ShieldCheck size={20} aria-hidden="true" />
            <span>
              <strong>独立管理鉴权</strong>
              <small>会话凭据不会提供给推理端点</small>
            </span>
          </div>
        </section>

        <section className="panel auth-card" aria-label="管理员登录表单">
          <div className="auth-card__heading">
            <span className="eyebrow">安全会话</span>
            <h2>管理员登录</h2>
            <p>登录状态由安全 Cookie 维护，本页面不会持久化密码。</p>
          </div>
          {notice && (
            <div className="form-notice" role="status">
              <Check size={17} aria-hidden="true" />
              <span>{notice}</span>
            </div>
          )}
          {error && <FormAlert message={error} />}
          <form className="auth-form" onSubmit={(event) => void submit(event)} noValidate>
            <div className="form-field">
              <label htmlFor="login-username">用户名</label>
              <input
                id="login-username"
                name="username"
                autoComplete="username"
                autoFocus
                value={username}
                onChange={(event) => setUsername(event.target.value)}
                disabled={pending}
                required
              />
            </div>
            <div className="form-field">
              <label htmlFor="login-password">密码</label>
              <input
                id="login-password"
                name="password"
                type="password"
                autoComplete="current-password"
                value={password}
                onChange={(event) => setPassword(event.target.value)}
                disabled={pending}
                required
              />
            </div>
            <button
              className="button button--primary button--full"
              type="submit"
              disabled={pending}
            >
              <LogIn size={17} aria-hidden="true" />
              {pending ? '正在验证…' : '登录管理控制台'}
            </button>
          </form>
        </section>
      </div>
    </AuthFrame>
  );
}

function StartupPage({ error, onRetry }: { error?: string; onRetry: () => void }) {
  return (
    <AuthFrame>
      <section className="panel startup-card" aria-busy={!error}>
        {error ? (
          <>
            <span className="startup-card__icon startup-card__icon--error">
              <AlertTriangle size={25} aria-hidden="true" />
            </span>
            <span className="eyebrow">启动检查失败</span>
            <h1>无法确认系统状态</h1>
            <p role="alert">{error}</p>
            <button className="button button--primary" type="button" onClick={onRetry}>
              <RefreshCw size={17} aria-hidden="true" /> 重新检测
            </button>
          </>
        ) : (
          <div role="status" aria-live="polite">
            <span className="startup-card__icon">
              <RefreshCw className="spin" size={25} aria-hidden="true" />
            </span>
            <span className="eyebrow">安全启动检查</span>
            <h1>正在确认初始化与会话状态</h1>
            <p>正在连接本机 TokenManager 管理服务…</p>
          </div>
        )}
      </section>
    </AuthFrame>
  );
}

function PlannedPage({ page }: { page: DashboardPage }) {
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

function PageContent({
  page,
  health,
  session,
}: {
  page: 'overview' | DashboardPage;
  health: HealthState;
  session: AuthSession;
}) {
  if (page === 'overview') return <OverviewPage health={health} session={session} />;
  if (page === 'backends') return <BackendsPage />;
  if (page === 'models') return <ModelsPage />;
  if (page === 'keys') return <APIKeysPage />;
  if (page === 'usage') return <UsagePage />;
  if (page === 'billing') return <BillingPage />;
  if (page === 'alerts') return <AlertsPage />;
  return <PlannedPage page={page} />;
}

export default function App() {
  const page = useHashPage();
  const [auth, setAuth] = useState<AuthState>({ status: 'loading' });
  const [mobileNavOpen, setMobileNavOpen] = useState(false);
  const [logoutPending, setLogoutPending] = useState(false);
  const [dashboardError, setDashboardError] = useState('');
  const bootstrapAttempt = useRef(0);
  const { health, checkedAt, check } = useGatewayHealth(auth.status === 'authenticated');

  const bootstrap = useCallback(async () => {
    const attempt = bootstrapAttempt.current + 1;
    bootstrapAttempt.current = attempt;
    setAuth({ status: 'loading' });

    try {
      const setupStatus = await getSetupStatus();
      if (bootstrapAttempt.current !== attempt) return;
      if (setupStatus.required) {
        setAuth({ status: 'setup' });
        return;
      }

      try {
        const session = await getAdminSession();
        if (bootstrapAttempt.current === attempt) {
          setAuth({ status: 'authenticated', session });
        }
      } catch (cause) {
        if (bootstrapAttempt.current !== attempt) return;
        if (cause instanceof AdminApiError && cause.status === 401) {
          setAuth({ status: 'anonymous' });
          return;
        }
        setAuth({ status: 'error', message: adminErrorMessage(cause) });
      }
    } catch (cause) {
      if (bootstrapAttempt.current === attempt) {
        setAuth({ status: 'error', message: adminErrorMessage(cause) });
      }
    }
  }, []);

  useEffect(() => {
    void bootstrap();
    return () => {
      bootstrapAttempt.current += 1;
    };
  }, [bootstrap]);

  useEffect(() => {
    if (auth.status === 'setup') replacePage('setup');
    if (auth.status === 'anonymous') replacePage('login');
    if (auth.status === 'authenticated' && (page === 'setup' || page === 'login')) {
      replacePage('overview');
    }
  }, [auth.status, page]);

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
    if (page === 'login') return '管理员登录';
    return pageMeta[page].title;
  }, [page]);

  if (auth.status === 'loading') {
    return <StartupPage onRetry={() => void bootstrap()} />;
  }

  if (auth.status === 'error') {
    return <StartupPage error={auth.message} onRetry={() => void bootstrap()} />;
  }

  if (auth.status === 'setup') {
    return (
      <SetupPage
        onComplete={(session) => {
          setAuth({ status: 'authenticated', session, notice: 'Owner 已创建并安全登录。' });
          replacePage('overview');
        }}
        onRecheck={() => void bootstrap()}
      />
    );
  }

  if (auth.status === 'anonymous') {
    return (
      <LoginPage
        notice={auth.notice}
        onComplete={(session) => {
          setAuth({ status: 'authenticated', session });
          replacePage('overview');
        }}
      />
    );
  }

  const activePage: 'overview' | DashboardPage =
    page === 'setup' || page === 'login' ? 'overview' : page;

  const logout = async () => {
    setDashboardError('');
    setLogoutPending(true);
    try {
      await logoutAdmin();
      setAuth({ status: 'anonymous', notice: '你已安全退出管理控制台。' });
      replacePage('login');
    } catch (cause) {
      if (cause instanceof AdminApiError && cause.status === 401) {
        setAuth({ status: 'anonymous', notice: '管理会话已结束，请重新登录。' });
        replacePage('login');
      } else {
        setDashboardError(adminErrorMessage(cause));
      }
    } finally {
      setLogoutPending(false);
    }
  };

  return (
    <div className="app-shell">
      <a className="skip-link" href="#main-content">
        跳到主要内容
      </a>
      <Sidebar
        activePage={activePage}
        open={mobileNavOpen}
        onClose={() => setMobileNavOpen(false)}
        health={health}
      />
      <div className="app-main">
        <Header
          page={activePage}
          health={health}
          checkedAt={checkedAt}
          onRefresh={() => void check()}
          onOpenNav={() => setMobileNavOpen(true)}
          session={auth.session}
          onLogout={() => void logout()}
          logoutPending={logoutPending}
        />
        <main id="main-content" aria-label={pageLabel}>
          {dashboardError && (
            <div className="dashboard-alert" role="alert">
              <AlertTriangle size={18} aria-hidden="true" />
              <span>{dashboardError}</span>
              <button type="button" onClick={() => setDashboardError('')} aria-label="关闭错误提示">
                <X size={16} aria-hidden="true" />
              </button>
            </div>
          )}
          {auth.notice && (
            <div className="dashboard-notice" role="status">
              <Check size={17} aria-hidden="true" /> {auth.notice}
            </div>
          )}
          <PageContent page={activePage} health={health} session={auth.session} />
        </main>
        <footer className="app-footer">
          <span>TokenManager · Local inference gateway</span>
          <span>
            <Database size={14} /> SQLite WAL · 单实例
          </span>
        </footer>
      </div>
    </div>
  );
}
