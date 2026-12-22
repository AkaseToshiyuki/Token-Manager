import { useTheme } from './theme';
import { RefreshSeconds, refreshChoices, useRefreshPreference } from './pagePolling';
// appVersion 仅作为离线/旧后端的回退显示来源；实际显示优先取后端
// server-info（见 ServerVersionProvider），web/package.json 不再是 UI 版本数据源。
import { version as appVersion } from '../package.json';
import SettingsPage from './SettingsPage';
import AuditPage from './AuditPage';
import {
  AlertTriangle,
  BarChart3,
  Bell,
  Check,
  CircleDollarSign,
  ClipboardList,
  Gauge,
  KeyRound,
  LogIn,
  LogOut,
  Menu,
  Moon,
  Sun,
  RefreshCw,
  Route,
  Server,
  Settings,
  ShieldCheck,
  UserRoundCog,
  X,
  type LucideIcon,
} from 'lucide-react';
import {
  type FormEvent,
  type ReactNode,
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from 'react';
import {
  AdminApiError,
  type AuthSession,
  adminErrorMessage,
  adminSessionGeneration,
  endAdminSession,
  getAdminSession,
  getServerInfo,
  getSetupStatus,
  loginAdmin,
  logoutAdmin,
  onAdminSessionEnd,
  readCookie,
  setupAdmin,
} from './adminApi';
import BackendsPage from './BackendsPage';
import APIKeysPage from './APIKeysPage';
import ModelsPage from './ModelsPage';
import UsagePage from './UsagePage';
import BillingPage from './BillingPage';
import AlertsPage from './AlertsPage';
import OverviewPage from './OverviewPage';
import { pageHref, resolvePage, type PageId } from './navigation';

type NavItem = {
  id: PageId;
  label: string;
  icon: LucideIcon;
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
  { id: 'backends', label: '后端服务', icon: Server },
  { id: 'models', label: '模型与路由', icon: Route },
  { id: 'keys', label: 'API Keys', icon: KeyRound },
];

const operationNavigation: NavItem[] = [
  { id: 'usage', label: '用量分析', icon: BarChart3 },
  { id: 'billing', label: '计费与账单', icon: CircleDollarSign },
  { id: 'alerts', label: '告警中心', icon: Bell },
  { id: 'audit', label: '审计日志', icon: ClipboardList },
];

const pageMeta: Record<DashboardPage, { title: string; icon: LucideIcon }> = {
  backends: { title: '后端服务', icon: Server },
  models: { title: '模型与路由', icon: Route },
  keys: { title: 'API Keys', icon: KeyRound },
  usage: { title: '用量分析', icon: BarChart3 },
  billing: { title: '计费与账单', icon: CircleDollarSign },
  alerts: { title: '告警中心', icon: Bell },
  audit: { title: '审计日志', icon: ClipboardList },
  settings: { title: '系统设置', icon: Settings },
};
function currentPageFromLocation(): PageId {
  if (typeof window === 'undefined') return 'overview';
  return resolvePage(window.location.hash);
}

// 版本号显示的单一数据源：后端 GET /api/admin/v1/server-info 的 version。
// 请求失败（旧版本后端未提供该端点、网络异常）时回退为构建期从
// web/package.json 注入的版本，保证角标始终可显示。
const ServerVersionContext = createContext<string>(appVersion);

function useServerVersion(): string {
  const [version, setVersion] = useState(appVersion);
  useEffect(() => {
    let cancelled = false;
    getServerInfo()
      .then((info) => {
        if (!cancelled && info.version) setVersion(info.version);
      })
      .catch(() => {
        // 回退到构建期版本，不打扰用户。
      });
    return () => {
      cancelled = true;
    };
  }, []);
  return version;
}

function ServerVersionProvider({ children }: { children: ReactNode }) {
  const version = useServerVersion();
  return <ServerVersionContext.Provider value={version}>{children}</ServerVersionContext.Provider>;
}

function useDisplayVersion(): string {
  return useContext(ServerVersionContext);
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
        {items.map(({ id, label, icon: Icon }) => (
          <a
            className={`nav-link ${activePage === id ? 'nav-link--active' : ''}`}
            href={pageHref(id)}
            key={id}
            onClick={onNavigate}
            aria-current={activePage === id ? 'page' : undefined}
          >
            <Icon size={18} strokeWidth={1.8} aria-hidden="true" />
            <span>{label}</span>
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
}: {
  activePage: PageId;
  open: boolean;
  onClose: () => void;
}) {
  const displayVersion = useDisplayVersion();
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
              <small className="brand-version">v{displayVersion}</small>
            </span>
          </a>
          <button className="icon-button sidebar__close" onClick={onClose} aria-label="关闭导航">
            <X size={20} />
          </button>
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
          </a>
        </div>
      </aside>
    </>
  );
}

function Header({
  appearance,
  page,
  health,
  checkedAt,
  onRefresh,
  onOpenNav,
  session,
  onLogout,
  logoutPending,
  seconds,
  onSeconds,
}: {
  appearance: ReturnType<typeof useTheme>;
  page: PageId;
  health: HealthState;
  checkedAt: Date | null;
  onRefresh: () => void;
  onOpenNav: () => void;
  session: AuthSession;
  onLogout: () => void;
  logoutPending: boolean;
  seconds: number;
  onSeconds: (n: number) => void;
}) {
  const displayVersion = useDisplayVersion();
  const mode = appearance.theme === 'dark' ? '切换到浅色模式' : '切换到深色模式';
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
          <span className="mobile-brand">
            TokenManager <small>v{displayVersion}</small>
          </span>
          <h1>{title}</h1>
        </div>
      </div>
      <div className="topbar__actions">
        <button
          className="icon-button theme-toggle"
          type="button"
          aria-label={mode}
          title={mode}
          onClick={appearance.toggle}
        >
          {appearance.theme === 'dark' ? <Sun size={18} /> : <Moon size={18} />}
        </button>
        <label className="refresh-choice">
          <RefreshCw size={14} aria-hidden="true" />
          <select
            aria-label="自动刷新间隔"
            value={seconds}
            onChange={(e) => onSeconds(Number(e.target.value))}
          >
            {refreshChoices.map((n) => (
              <option key={n} value={n}>
                {n} 秒
              </option>
            ))}
          </select>
        </label>
        <button
          className="health-pill"
          type="button"
          onClick={onRefresh}
          aria-label={
            health === 'checking'
              ? '检查网关状态'
              : health === 'reachable'
                ? '网关正常，重新检查'
                : '网关未连接，重新检查'
          }
          title={checkedAt ? `上次检查：${checkedAt.toLocaleTimeString('zh-CN')}` : '检查服务状态'}
        >
          <StatusDot state={health} />
          <span>
            {health === 'checking' ? '检查中' : health === 'reachable' ? '网关正常' : '网关未连接'}
          </span>
          <RefreshCw className={health === 'checking' ? 'spin' : ''} size={15} aria-hidden="true" />
        </button>
        <div className="account-chip" aria-label="当前管理员">
          <span>{session.user.username}</span>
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

function AuthBrand() {
  const displayVersion = useDisplayVersion();
  return (
    <div className="auth-brand" aria-label="TokenManager">
      <span className="brand__mark" aria-hidden="true">
        T
      </span>
      <span>
        <strong>TokenManager</strong>
        <small className="brand-version">v{displayVersion}</small>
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
        <span>管理控制台 · {window.location.host}</span>
      </header>
      <main id="main-content" className="auth-shell__main">
        {children}
      </main>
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
    if (Array.from(password).length < 8) {
      setError('Owner 密码至少需要 8 个字符。');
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
          <h1 id="setup-title">创建系统唯一的初始 Owner</h1>
        </section>

        <section className="panel auth-card" aria-label="Owner 初始化表单">
          <div className="auth-card__heading">
            <h2>管理员账户</h2>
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
              <small id="setup-token-help">见部署目录中的 setup-token 文件。</small>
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
                minLength={8}
                aria-describedby="setup-password-help"
              />
              <small id="setup-password-help">至少 8 个字符。</small>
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
          <h1 id="login-title">登录 TokenManager</h1>
        </section>

        <section className="panel auth-card" aria-label="管理员登录表单">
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
            <h1>正在确认初始化与会话状态</h1>
          </div>
        )}
      </section>
    </AuthFrame>
  );
}

function PageContent({ page }: { page: 'overview' | DashboardPage }) {
  if (page === 'overview') return <OverviewPage />;
  if (page === 'backends') return <BackendsPage />;
  if (page === 'models') return <ModelsPage />;
  if (page === 'settings') return <SettingsPage />;
  if (page === 'audit') return <AuditPage />;
  if (page === 'keys') return <APIKeysPage />;
  if (page === 'usage') return <UsagePage />;
  if (page === 'billing') return <BillingPage />;
  return <AlertsPage />;
}

export default function App() {
  // 版本号单一数据源：挂载时向后端 server-info 拉取一次，失败回退
  // 构建期 package.json 版本。全树经 Context 共享，避免多处重复请求。
  return (
    <ServerVersionProvider>
      <AppShell />
    </ServerVersionProvider>
  );
}

function AppShell() {
  const appearance = useTheme();
  const page = useHashPage();
  const preference = useRefreshPreference();
  const [auth, setAuth] = useState<AuthState>({ status: 'loading' });
  const [mobileNavOpen, setMobileNavOpen] = useState(false);
  const [logoutPending, setLogoutPending] = useState(false);
  const [dashboardError, setDashboardError] = useState('');
  const bootstrapAttempt = useRef(0);
  const { health, checkedAt, check } = useGatewayHealth(auth.status === 'authenticated');

  useEffect(
    () =>
      onAdminSessionEnd((reason) => {
        bootstrapAttempt.current += 1;
        setMobileNavOpen(false);
        setDashboardError('');
        setLogoutPending(false);
        setAuth({
          status: 'anonymous',
          notice:
            reason === 'csrf_missing'
              ? '退出未完成，请重新登录。'
              : reason === 'logout'
                ? '已退出登录。'
                : '管理会话已结束，请重新登录。',
        });
        replacePage('login');
      }),
    [],
  );

  useEffect(() => {
    if (auth.status !== 'authenticated') return;
    let active = true;
    let checking = false;
    const checkSession = () => {
      if (checking || document.hidden) return;
      checking = true;
      void getAdminSession()
        .then((session) => {
          if (active)
            setAuth((current) =>
              current.status === 'authenticated' ? { ...current, session } : current,
            );
        })
        .catch(() => {})
        .finally(() => {
          checking = false;
        });
    };
    const checkCookies = () => {
      if (!readCookie('tm_admin_csrf')) checkSession();
    };
    const onVisible = () => {
      if (!document.hidden) checkSession();
    };
    const interval = window.setInterval(checkCookies, 30_000);
    window.addEventListener('focus', checkSession);
    document.addEventListener('visibilitychange', onVisible);
    return () => {
      active = false;
      window.clearInterval(interval);
      window.removeEventListener('focus', checkSession);
      document.removeEventListener('visibilitychange', onVisible);
    };
  }, [auth.status]);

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
          setAuth({ status: 'authenticated', session, notice: 'Owner 已创建。' });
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
    const generation = adminSessionGeneration();
    setDashboardError('');
    setLogoutPending(true);
    try {
      await logoutAdmin();
    } catch (cause) {
      if (adminSessionGeneration() !== generation) return;
      if (cause instanceof AdminApiError && cause.status === 401) {
        setAuth({ status: 'anonymous', notice: '管理会话已结束，请重新登录。' });
        replacePage('login');
      } else if (cause instanceof AdminApiError && cause.code === 'missing_csrf') {
        endAdminSession('csrf_missing', generation);
      } else {
        setDashboardError(adminErrorMessage(cause));
      }
    } finally {
      if (adminSessionGeneration() === generation) setLogoutPending(false);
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
      />
      <div className="app-main">
        <Header
          appearance={appearance}
          seconds={preference.seconds}
          onSeconds={preference.change}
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
          <RefreshSeconds.Provider value={preference.seconds}>
            <PageContent key={auth.session.user.id} page={activePage} />
          </RefreshSeconds.Provider>
        </main>
      </div>
    </div>
  );
}
