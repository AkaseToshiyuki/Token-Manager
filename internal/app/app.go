// Package app wires TokenManager's process-level dependencies and lifecycle.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/admin"
	"github.com/AkaseToshiyuki/TokenManager/internal/alerts"
	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/auth"
	"github.com/AkaseToshiyuki/TokenManager/internal/backendservice"
	"github.com/AkaseToshiyuki/TokenManager/internal/billing"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/config"
	"github.com/AkaseToshiyuki/TokenManager/internal/inference"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/quota"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/security/masterkey"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
	"github.com/AkaseToshiyuki/TokenManager/internal/webui"
)

const readinessTimeout = time.Second
const handlerFinalizationTimeout = 3 * time.Second

var ErrServingInstanceActive = errors.New("another TokenManager service owns this database")

// App owns the database and all enabled HTTP listeners.
type App struct {
	stopMaintenance   func()
	config            config.Config
	logger            *slog.Logger
	store             *store.Store
	servingLock       *os.File
	auth              *auth.Service
	catalog           *catalog.Repository
	apiKeys           *apikey.Repository
	chat              *inference.Service
	metering          *metering.Repository
	billing           *billing.Repository
	alerts            *alerts.Repository
	alertWorker       *alerts.Worker
	backendManagement *backendservice.ManagementService
	healthMonitor     *backendservice.Monitor
	discoveryMonitor  *backendservice.DiscoveryMonitor
	schedulerBroker   *scheduler.Broker
	performance       *admin.PerformanceMonitor

	listeners []*server.Listener
	serveErr  chan error
	ready     atomic.Bool

	lifecycleMu    sync.Mutex
	started        bool
	stopped        bool
	closeOnce      sync.Once
	closeErr       error
	drainCloseOnce sync.Once
}

// New opens storage, applies migrations, and constructs all enabled listener
// trees. Network addresses are bound by Start.
func New(ctx context.Context, cfg config.Config, logger *slog.Logger) (*App, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate config: %w", err)
	}
	if logger == nil {
		logger = slog.Default()
	}
	servingLock, err := acquireServingLock(cfg.Database.Path)
	if err != nil {
		return nil, err
	}
	keepLock := false
	defer func() {
		if !keepLock && servingLock != nil {
			_ = servingLock.Close()
		}
	}()
	database, err := store.Open(ctx, cfg.Database.Path)
	if err != nil {
		return nil, err
	}
	setupTokenPath, err := effectiveSetupTokenPath(cfg, database)
	if err != nil {
		return nil, errors.Join(err, database.Close())
	}
	masterKeyPath, err := effectiveMasterKeyPath(cfg, database)
	if err != nil {
		return nil, errors.Join(err, database.Close())
	}
	if err := validateSecurityPathCollisions(database.Path(), setupTokenPath, masterKeyPath); err != nil {
		return nil, errors.Join(err, database.Close())
	}
	key, err := masterkey.LoadOrCreate(ctx, database.DB(), masterKeyPath)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("initialize master key: %w", err), database.Close())
	}
	// Re-check after O_EXCL creation so paths aliased through an existing
	// ancestor symlink cannot converge only when the final file appears.
	if err := validateSecurityPathCollisions(database.Path(), setupTokenPath, masterKeyPath); err != nil {
		key.Destroy()
		return nil, errors.Join(err, database.Close())
	}
	keyMaterial := key.Bytes()
	catalogRepository, catalogErr := catalog.NewRepository(database.DB(), keyMaterial)
	apiKeyRepository, apiKeyErr := apikey.NewRepository(database.DB(), keyMaterial)
	alertRepository, alertErr := alerts.NewRepository(database.DB(), alerts.WithMasterKey(keyMaterial))
	clear(keyMaterial)
	key.Destroy()
	if catalogErr != nil {
		return nil, errors.Join(fmt.Errorf("initialize Backend catalog: %w", catalogErr), database.Close())
	}
	if apiKeyErr != nil {
		return nil, errors.Join(fmt.Errorf("initialize API Key repository: %w", apiKeyErr), database.Close())
	}
	if alertErr != nil {
		return nil, errors.Join(fmt.Errorf("initialize alert repository: %w", alertErr), database.Close())
	}
	allowedPrefixes, err := cfg.AdditionalAllowedPrefixes()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("initialize upstream policy: %w", err), database.Close())
	}
	meteringRepository, err := metering.NewRepository(database.DB())
	if err != nil {
		return nil, errors.Join(fmt.Errorf("initialize metering repository: %w", err), database.Close())
	}
	billingRepository, err := billing.NewRepository(database.DB())
	if err != nil {
		return nil, errors.Join(fmt.Errorf("initialize billing repository: %w", err), database.Close())
	}
	alertWorker, err := alerts.NewWorker(alertRepository, alerts.SMTPSender{}, func(err error) {
		logger.Error("reconcile alert incidents", "component", "alerts", "error", err)
	})
	if err != nil {
		return nil, errors.Join(fmt.Errorf("initialize alert worker: %w", err), database.Close())
	}
	schedulerBroker := scheduler.NewBroker()
	settings, err := catalogRepository.GetSchedulerSettings(ctx)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("read scheduler settings: %w", err), database.Close())
	}
	schedulerBroker.ApplyQueueLimits(settings.Revision, settings.MaxQueued, settings.MaxQueueWork, *settings.Policy)
	quotaLimiter := quota.NewLimiter(meteringRepository)
	chatService, err := inference.NewService(catalogRepository, schedulerBroker, inference.Options{
		ClaudeWebSearchPort:    cfg.Listeners.Anthropic.WebSearchPort,
		Logger:                 logger.With("component", "inference"),
		MetricsBackendIDs:      cfg.Upstream.MetricsBackendIDs,
		AdditionalAllowedCIDRs: allowedPrefixes,
		Meter:                  meteringRepository,
		Limiter:                quotaLimiter,
		OnHealthError:          func(err error) { logger.Error("record inference health signal", "component", "health", "error", err) },
		OnMeteringError: func(err error) {
			logger.Error("persist inference metering", "component", "metering", "error", err)
		},
	})
	if err != nil {
		return nil, errors.Join(fmt.Errorf("initialize inference service: %w", err), database.Close())
	}
	coordinator := backendservice.ProcessCoordinator()
	prober, err := backendservice.NewProber(backendservice.Options{
		AdditionalAllowedCIDRs: allowedPrefixes,
		Coordinator:            coordinator,
	})
	if err != nil {
		return nil, errors.Join(fmt.Errorf("initialize Backend prober: %w", err), database.Close())
	}
	healthService, err := backendservice.NewActiveHealthService(
		catalogRepository, prober, backendservice.ActiveHealthOptions{OnLoad: schedulerBroker.ObserveLoad},
	)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("initialize Backend health service: %w", err), database.Close())
	}
	discoveryService, err := backendservice.NewActiveDiscoveryService(catalogRepository, prober)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("initialize Backend discovery service: %w", err), database.Close())
	}
	healthMonitor, err := backendservice.NewMonitor(
		catalogRepository, healthService, backendservice.MonitorOptions{},
	)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("initialize Backend health monitor: %w", err), database.Close())
	}
	discoveryMonitor, err := backendservice.NewDiscoveryMonitor(
		catalogRepository, discoveryService, backendservice.DiscoveryMonitorOptions{},
	)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("initialize Backend discovery monitor: %w", err), database.Close())
	}
	backendManagement, err := backendservice.NewManagementService(
		catalogRepository, prober, healthService, discoveryService,
	)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("initialize Backend management service: %w", err), database.Close())
	}
	authService, err := newAuthService(ctx, cfg, database)
	if err != nil {
		return nil, errors.Join(err, database.Close())
	}
	setupRequired, err := authService.SetupStatus(ctx)
	if err != nil {
		return nil, errors.Join(err, database.Close())
	}
	if setupRequired {
		if !cfg.Listeners.Admin.Enabled {
			return nil, errors.Join(errors.New("admin listener must be enabled until first-run setup is complete"), database.Close())
		}
	}

	application := &App{
		config:            cfg,
		logger:            logger,
		store:             database,
		servingLock:       servingLock,
		auth:              authService,
		catalog:           catalogRepository,
		apiKeys:           apiKeyRepository,
		chat:              chatService,
		metering:          meteringRepository,
		billing:           billingRepository,
		alerts:            alertRepository,
		alertWorker:       alertWorker,
		backendManagement: backendManagement,
		healthMonitor:     healthMonitor,
		discoveryMonitor:  discoveryMonitor,
		schedulerBroker:   schedulerBroker,
		serveErr:          make(chan error, 1),
	}
	if err := application.buildListeners(); err != nil {
		return nil, errors.Join(err, database.Close())
	}
	keepLock = true
	return application, nil
}

func (a *App) buildListeners() error {
	readiness := func(ctx context.Context) error {
		if !a.ready.Load() {
			return errors.New("application startup is incomplete")
		}
		probeContext, cancel := context.WithTimeout(ctx, readinessTimeout)
		defer cancel()
		return a.store.Ping(probeContext)
	}

	if a.config.Listeners.Admin.Enabled {
		a.performance = admin.NewPerformanceMonitor(a.catalog, a.schedulerBroker, a.chat.Inflight())
	}
	adminAPI := admin.NewHandler(a.auth, admin.Options{
		InferenceAddresses: a.Addresses,
		CookieSecure:       a.config.Security.SessionCookieSecure,
		MaxJSONBodyBytes:   a.config.Security.MaxJSONBodyBytes,
		Backends:           a.backendManagement,
		APIKeys:            a.apiKeys,
		Catalog:            a.catalog,
		Metering:           a.metering,
		Billing:            a.billing,
		Alerts:             a.alerts,
		RuntimePressure:    a.schedulerBroker,
		Performance:        a.performance,
		Inflight:           a.chat.Inflight(),
	})
	definitions := []struct {
		name    string
		config  config.ListenerConfig
		handler http.Handler
	}{
		{"admin", a.config.Listeners.Admin, server.NewAdminHandler(readiness, webui.Handler(), adminAPI)},
		{"openai", a.config.Listeners.OpenAI, server.NewOpenAIHandler(a.apiKeys, a.catalog, a.chat)},
		{"anthropic", a.config.Listeners.Anthropic.ListenerConfig, server.NewAnthropicHandler(a.apiKeys, a.catalog, a.chat, a.config.Listeners.Anthropic.ModelAliases...)},
	}
	if a.config.SharedInferenceAddress() {
		mux := http.NewServeMux()
		mux.Handle("/v1/messages", definitions[2].handler)
		openai, claude := definitions[1].handler, definitions[2].handler
		models := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(r.Header.Values("x-api-key")) > 0 || len(r.Header.Values("anthropic-version")) > 0 {
				claude.ServeHTTP(w, r)
				return
			}
			openai.ServeHTTP(w, r)
		})
		mux.Handle("/v1/models", models)
		mux.Handle("/v1/models/", models)
		mux.Handle("/", openai)
		definitions[1].handler = mux
		definitions = definitions[:2]
	}
	for _, definition := range definitions {
		if !definition.config.Enabled {
			continue
		}
		handler := server.RequestMiddleware(definition.name, a.logger, definition.handler)
		listener, err := server.New(server.Options{
			Name:              definition.name,
			Address:           definition.config.Address,
			Handler:           handler,
			Logger:            a.logger.With("component", "http_server", "listener", definition.name),
			ReadHeaderTimeout: a.config.Server.ReadHeaderTimeout,
			ReadTimeout:       a.config.Server.ReadTimeout,
			WriteIdleTimeout:  a.config.Server.WriteIdleTimeout,
			IdleTimeout:       a.config.Server.IdleTimeout,
			MaxHeaderBytes:    a.config.Server.MaxHeaderBytes,
		})
		if err != nil {
			return err
		}
		a.listeners = append(a.listeners, listener)
	}
	return nil
}

func newAuthService(ctx context.Context, cfg config.Config, database *store.Store) (*auth.Service, error) {
	setupTokenPath, err := effectiveSetupTokenPath(cfg, database)
	if err != nil {
		return nil, err
	}
	collides, err := sameFilePath(setupTokenPath, database.Path())
	if err != nil {
		return nil, fmt.Errorf("compare setup token and database paths: %w", err)
	}
	if collides {
		return nil, errors.New("setup token path must differ from database path")
	}
	return auth.New(ctx, database.DB(), auth.Config{
		SetupTokenPath:     setupTokenPath,
		SessionAbsoluteTTL: cfg.Security.SessionAbsoluteTTL,
		SessionIdleTTL:     cfg.Security.SessionIdleTTL,
		LoginMaxFails:      cfg.Security.LoginMaxFailures,
		LoginBaseDelay:     cfg.Security.LoginBaseDelay,
		Lockout:            cfg.Security.LoginLockout,
	})
}

func effectiveSetupTokenPath(cfg config.Config, database *store.Store) (string, error) {
	if cfg.Security.SetupTokenPath != "" {
		return cfg.Security.SetupTokenPath, nil
	}
	if database.Path() == ":memory:" {
		return "", errors.New("security.setup_token_path is required for an in-memory database")
	}
	return filepath.Join(filepath.Dir(database.Path()), "setup-token"), nil
}

func effectiveMasterKeyPath(cfg config.Config, database *store.Store) (string, error) {
	if cfg.Security.MasterKeyPath != "" {
		return cfg.Security.MasterKeyPath, nil
	}
	if database.Path() == ":memory:" {
		return "", errors.New("security.master_key_path is required for an in-memory database")
	}
	return filepath.Join(filepath.Dir(database.Path()), "master-key"), nil
}

func validateSecurityPathCollisions(databasePath, setupTokenPath, masterKeyPath string) error {
	type pathPair struct {
		leftName  string
		leftPath  string
		rightName string
		rightPath string
	}
	pairs := []pathPair{
		{"security.master_key_path", masterKeyPath, "security.setup_token_path", setupTokenPath},
	}
	if databasePath != ":memory:" {
		pairs = append(pairs,
			pathPair{"security.setup_token_path", setupTokenPath, "database.path", databasePath},
			pathPair{"security.master_key_path", masterKeyPath, "database.path", databasePath},
		)
	}
	for _, pair := range pairs {
		collides, err := sameFilePath(pair.leftPath, pair.rightPath)
		if err != nil {
			return fmt.Errorf("compare %s and %s: %w", pair.leftName, pair.rightName, err)
		}
		if collides {
			return fmt.Errorf("%s must differ from %s", pair.leftName, pair.rightName)
		}
	}
	return nil
}

func sameFilePath(left, right string) (bool, error) {
	leftAbsolute, err := filepath.Abs(left)
	if err != nil {
		return false, err
	}
	rightAbsolute, err := filepath.Abs(right)
	if err != nil {
		return false, err
	}
	if filepath.Clean(leftAbsolute) == filepath.Clean(rightAbsolute) {
		return true, nil
	}
	leftInfo, leftErr := os.Stat(leftAbsolute)
	rightInfo, rightErr := os.Stat(rightAbsolute)
	if leftErr == nil && rightErr == nil {
		return os.SameFile(leftInfo, rightInfo), nil
	}
	if leftErr != nil && !errors.Is(leftErr, os.ErrNotExist) {
		return false, leftErr
	}
	if rightErr != nil && !errors.Is(rightErr, os.ErrNotExist) {
		return false, rightErr
	}
	return false, nil
}

// ResetOwnerPassword performs local database recovery without opening any
// network listener. Existing sessions for the Owner are revoked atomically.
func ResetOwnerPassword(ctx context.Context, cfg config.Config, username, password string) error {
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("validate config: %w", err)
	}
	database, err := store.Open(ctx, cfg.Database.Path)
	if err != nil {
		return err
	}
	defer database.Close()
	authService, err := newAuthService(ctx, cfg, database)
	if err != nil {
		return err
	}
	return authService.ResetOwnerPassword(ctx, username, password)
}

// Start synchronously binds every enabled listener. If any bind fails, all
// listeners already started during this call are closed before returning.
func (a *App) Start(ctx context.Context) error {
	a.lifecycleMu.Lock()
	defer a.lifecycleMu.Unlock()
	if ctx == nil {
		return errors.New("application start context is required")
	}
	if a.started {
		return errors.New("application already started")
	}
	if a.stopped {
		return errors.New("application already stopped")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	monitorContext := context.Background()
	if err := a.healthMonitor.Start(monitorContext); err != nil {
		a.stopped = true
		return fmt.Errorf("start Backend health monitor: %w", err)
	}
	if err := a.metering.RecoverInterrupted(ctx); err != nil {
		a.healthMonitor.Stop()
		a.stopped = true
		return fmt.Errorf("recover interrupted inference requests: %w", err)
	}
	if err := a.discoveryMonitor.Start(monitorContext); err != nil {
		a.healthMonitor.Stop()
		a.stopped = true
		return fmt.Errorf("start Backend discovery monitor: %w", err)
	}
	if err := a.alertWorker.Start(monitorContext); err != nil {
		a.discoveryMonitor.Stop()
		a.healthMonitor.Stop()
		a.stopped = true
		return fmt.Errorf("start alert worker: %w", err)
	}

	started := make([]*server.Listener, 0, len(a.listeners))
	for _, listener := range a.listeners {
		if err := listener.Start(ctx); err != nil {
			a.alertWorker.Stop()
			a.discoveryMonitor.Stop()
			a.healthMonitor.Stop()
			a.stopped = true
			var rollbackErrors []error
			for _, active := range started {
				rollbackErrors = append(rollbackErrors, active.Close())
			}
			return errors.Join(append([]error{err}, rollbackErrors...)...)
		}
		started = append(started, listener)
	}
	a.startMaintenance()
	a.started = true
	a.ready.Store(true)

	for _, listener := range a.listeners {
		go a.watch(listener)
		a.logger.Info("listener started", "component", "lifecycle", "listener", listener.Name(), "address", listener.Address())
	}
	return nil
}

func (a *App) watch(listener *server.Listener) {
	if err := <-listener.Done(); err != nil {
		wrapped := fmt.Errorf("listener %s failed: %w", listener.Name(), err)
		select {
		case a.serveErr <- wrapped:
		default:
		}
	}
}

// Run starts the application, waits for cancellation or a listener failure,
// and then drains requests using the configured shutdown deadline.
func (a *App) Run(ctx context.Context) error {
	if err := a.Start(ctx); err != nil {
		return err
	}

	var runErr error
	select {
	case <-ctx.Done():
		a.logger.Info("shutdown requested", "component", "lifecycle")
	case runErr = <-a.serveErr:
	}

	shutdownContext, cancel := context.WithTimeout(context.Background(), a.config.Server.ShutdownTimeout)
	defer cancel()
	return errors.Join(runErr, a.Shutdown(shutdownContext))
}

// Shutdown stops readiness first, drains every listener in parallel, forcibly
// closes listeners that exceed the deadline, awaits handler finalizers, then closes SQLite.
func (a *App) Shutdown(ctx context.Context) error {
	a.lifecycleMu.Lock()
	if a.stopped {
		a.lifecycleMu.Unlock()
		return nil
	}
	a.stopped = true
	a.ready.Store(false)
	started := a.started
	a.lifecycleMu.Unlock()

	var shutdownErrors []error
	a.discoveryMonitor.Stop()
	a.healthMonitor.Stop()
	a.alertWorker.Stop()
	if a.stopMaintenance != nil {
		a.stopMaintenance()
	}
	if started {
		results := make(chan error, len(a.listeners))
		for _, listener := range a.listeners {
			go func(active *server.Listener) {
				err := active.Shutdown(ctx)
				if err != nil {
					err = errors.Join(err, active.Close())
				}
				results <- err
			}(listener)
		}
		for range a.listeners {
			shutdownErrors = append(shutdownErrors, <-results)
		}
	}
	shutdownErrors = append(shutdownErrors, a.drainAndCloseStore())
	err := errors.Join(shutdownErrors...)
	if err != nil {
		a.logger.Error("shutdown completed with errors", "component", "lifecycle", "error", err)
	} else {
		a.logger.Info("shutdown complete", "component", "lifecycle")
	}
	return err
}

// Close releases resources immediately. It is safe to defer after Run.
func (a *App) Close() error {
	a.ready.Store(false)
	a.lifecycleMu.Lock()
	a.stopped = true
	a.lifecycleMu.Unlock()
	a.discoveryMonitor.Stop()
	a.healthMonitor.Stop()
	a.alertWorker.Stop()
	if a.stopMaintenance != nil {
		a.stopMaintenance()
	}
	var closeErrors []error
	for _, listener := range a.listeners {
		closeErrors = append(closeErrors, listener.Close())
	}
	closeErrors = append(closeErrors, a.drainAndCloseStore())
	return errors.Join(closeErrors...)
}

func (a *App) drainAndCloseStore() error {
	ctx, cancel := context.WithTimeout(context.Background(), handlerFinalizationTimeout)
	defer cancel()
	for _, listener := range a.listeners {
		if err := listener.WaitDrained(ctx); err != nil {
			// Never close SQLite under a still-running finalizer. Return a bounded
			// failure and arrange resource cleanup when those handlers actually exit.
			a.drainCloseOnce.Do(func() {
				go func() {
					for _, active := range a.listeners {
						_ = active.WaitDrained(context.Background())
					}
					if err := a.closeStore(); err != nil {
						a.logger.Error("deferred storage close failed", "component", "lifecycle", "error", err)
					}
				}()
			})
			return err
		}
	}
	return a.closeStore()
}

// Ready reports whether startup completed and shutdown has not begun.
func (a *App) Ready() bool { return a.ready.Load() }

func (a *App) closeStore() error {
	a.closeOnce.Do(func() {
		a.closeErr = a.store.Close()
		if a.servingLock != nil {
			a.closeErr = errors.Join(a.closeErr, a.servingLock.Close())
		}
	})
	return a.closeErr
}

// Addresses returns the currently configured or bound listener addresses.
func (a *App) Addresses() map[string]string {
	addresses := make(map[string]string, len(a.listeners))
	for _, listener := range a.listeners {
		addresses[listener.Name()] = listener.Address()
	}
	if a.config.SharedInferenceAddress() {
		addresses["anthropic"] = addresses["openai"]
	}
	return addresses
}

// NewLogger constructs the process JSON logger at a validated level.
func NewLogger(output io.Writer, configuredLevel string) (*slog.Logger, error) {
	var level slog.Level
	switch strings.ToLower(configuredLevel) {
	case "debug":
		level = slog.LevelDebug
	case "info":
		level = slog.LevelInfo
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		return nil, fmt.Errorf("unsupported log level %q", configuredLevel)
	}
	return slog.New(slog.NewJSONHandler(output, &slog.HandlerOptions{Level: level})), nil
}

func (a *App) startMaintenance() {
	ctx, cancel := context.WithCancel(context.Background())
	var workers sync.WaitGroup
	a.stopMaintenance = func() { cancel(); workers.Wait() }
	if a.performance != nil {
		workers.Go(func() { a.performance.Run(ctx) })
	}
	workers.Go(func() {
		timer := time.NewTimer(0)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				n, err := a.metering.PruneTiming(ctx, 256)
				if err != nil && ctx.Err() == nil {
					a.logger.Error("statistics retention", "error", err)
				}
				delay := time.Minute
				if n == 256 {
					delay = time.Second
				}
				timer.Reset(delay)
			}
		}
	})
}
