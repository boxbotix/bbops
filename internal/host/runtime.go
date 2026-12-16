package host

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/boxbotix/bbops/internal/control"
	"github.com/boxbotix/bbops/internal/copfeeds"
	"github.com/boxbotix/bbops/internal/copmcp"
	"github.com/boxbotix/bbops/internal/copvocab"
	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/mavlink"
	"github.com/boxbotix/bbops/internal/tak"
	"github.com/c360studio/semengine/component"
	"github.com/c360studio/semengine/config"
	"github.com/c360studio/semengine/graph/kvcatalog"
	"github.com/c360studio/semengine/metric"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/payloadregistry"
	"github.com/c360studio/semengine/pkg/lifecycle"
	"github.com/c360studio/semengine/pkg/projection"
	"github.com/c360studio/semengine/service"
	"github.com/c360studio/semengine/types"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	defaultDataDir         = ".bbops/data"
	defaultUIDir           = "ui/build"
	embeddedNATSReadyBound = 10 * time.Second
	natsConnectBound       = 10 * time.Second
	// embeddedNATSMaxPending configures nats-server's per-connection pending byte
	// limit to 512 MiB per SemEngine docs/boot.md so concurrent whole-bucket
	// replays during warm restarts do not trigger slow-consumer disconnects.
	embeddedNATSMaxPending = 512 * 1024 * 1024
)

// Options configures a bbops embedded SemEngine + NATS/JetStream runtime instance.
type Options struct {
	ConfigPath             string
	DataDir                string
	NATSURL                string
	UIDir                  string
	TilesDir               string
	OGCSources             []OGCSourceConfig
	COPFeedsPath           string
	COPFeeds               []copfeeds.FeedConfig
	TAKConfigPath          string
	TAKConfig              *tak.Config
	CopilotConfigPath      string
	CopilotConfig          *copmcp.CopilotConfig
	AllowedHosts           []string
	AllowLoopbackUpstream  bool
	Version                string
	Overrides              PortOverrides
	Logger                 *slog.Logger
	Now                    func() time.Time
	RegisterPayloads       func(*payloadregistry.Registry) error
	Contracts              []projection.Contract
	beforeMigrationRead    func(ctx context.Context, client *natsclient.Client) error
	beforeMigrationCreate  func(ctx context.Context, client *natsclient.Client) error
	beforeMigrationUpdate  func(ctx context.Context, client *natsclient.Client, componentName string) error
	beforeOverrideSnapshot func(ctx context.Context, client *natsclient.Client, cfgMgr *config.Manager) error
	afterOverrideSnapshot  func(ctx context.Context, client *natsclient.Client, cfgMgr *config.Manager) error
	afterEndpointSnapshot  func(ctx context.Context, client *natsclient.Client, cfgMgr *config.Manager) error
}

// Runtime owns a started bbops host instance (embedded NATS/JetStream,
// ConfigManager, ServiceManager, MAVLink UDP ingest, UXS control service, and ADR-115 HTTP/WS surfaces).
type Runtime struct {
	endpoints       ResolvedEndpoints
	natsURL         string
	platform        types.PlatformMeta
	natsServer      *natsserver.Server
	natsClient      *natsclient.Client
	configManager   *config.Manager
	serviceManager  atomic.Pointer[service.Manager]
	mavlinkIngest   atomic.Pointer[mavlink.Component]
	controlService  *control.Service
	copFeedsService *copfeeds.Service
	takService      *tak.Service
	copMCPServer    *copmcp.Server
	serviceNames    []string
	mutations       *projection.MutationClient

	onReadinessCheck atomic.Pointer[func()]
	wsProxyCancel    context.CancelFunc
	started          atomic.Bool
	initialReady     atomic.Bool
	stopping         atomic.Bool
	stopMu           sync.Mutex
	closed           bool
}

// Start boots embedded NATS + JetStream (unless opts.NATSURL is set), ensures
// the ENTITY stream and kvcatalog retention invariants, starts ConfigManager and
// ServiceManager (including mavlink-ingest, graph-ingest, graph-index, graph-lexical,
// graph-query, graph-gateway, and dual output/websocket planes), and returns once
// listeners are bound. Callers awaiting full ADR-109 component readiness should call WaitReady.
func Start(ctx context.Context, opts Options) (*Runtime, error) {
	if ctx == nil {
		return nil, errors.New("host: nil context")
	}
	baseLogger := opts.Logger
	if baseLogger == nil {
		baseLogger = slog.Default()
	}

	// Validate both the persisted base flow and overridden runtime flow through
	// the single shared offline preparation path before starting NATS or touching disk.
	prepared, err := PrepareConfig(opts.ConfigPath, opts.Overrides, opts.Version)
	if err != nil {
		return nil, err
	}
	if err := ValidateTilesDir(opts.TilesDir, opts.OGCSources); err != nil {
		return nil, err
	}
	resolvedCOPFeeds, err := ValidateCOPFeeds(opts.COPFeedsPath, opts.COPFeeds)
	if err != nil {
		return nil, err
	}
	resolvedTAKCfg, err := ValidateTAKConfig(opts.TAKConfigPath, opts.TAKConfig)
	if err != nil {
		return nil, err
	}
	resolvedCopilotCfg, err := ValidateCopilotConfig(opts.CopilotConfigPath, opts.CopilotConfig)
	if err != nil {
		return nil, err
	}
	if err := ValidateAllowedHosts(opts.AllowedHosts); err != nil {
		return nil, err
	}
	baseCfg := prepared.Base

	wsProxyCtx, wsProxyCancel := context.WithCancel(context.Background())
	rt := &Runtime{wsProxyCancel: wsProxyCancel}
	cleanup := func(cause error) (*Runtime, error) {
		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = rt.Stop(stopCtx)
		return nil, cause
	}

	dataDir := opts.DataDir
	if dataDir == "" {
		dataDir = defaultDataDir
	}
	rawNATSURL := strings.TrimSpace(opts.NATSURL)
	if rawNATSURL == "" {
		srv, err := startEmbeddedNATS(ctx, filepath.Join(dataDir, "jetstream"))
		if err != nil {
			return nil, err
		}
		rt.natsServer = srv
		rawNATSURL = srv.ClientURL()
	}
	redactedNATSURL := RedactNATSURL(rawNATSURL)
	secrets := extractNATSURLSecrets(rawNATSURL)
	secrets = append(secrets, copfeeds.Config{Feeds: resolvedCOPFeeds}.SecretStrings()...)
	secrets = append(secrets, resolvedTAKCfg.SecretStrings()...)
	secrets = append(secrets, resolvedCopilotCfg.SecretStrings()...)
	logger := newRedactingLogger(baseLogger, secrets)

	rt.natsURL = redactedNATSURL
	baseCfg.NATS.URLs = []string{redactedNATSURL}

	metricsRegistry := metric.NewMetricsRegistry()
	client, err := openNATSClient(ctx, rawNATSURL, logger, secrets, metricsRegistry)
	if err != nil {
		return cleanup(err)
	}
	rt.natsClient = client

	cfgMgr, err := config.NewConfigManager(baseCfg.Clone(), client, logger)
	if err != nil {
		return cleanup(fmt.Errorf("create config manager: %w", err))
	}
	if err := cfgMgr.Start(ctx); err != nil {
		return cleanup(fmt.Errorf("start config manager: %w", err))
	}
	rt.configManager = cfgMgr

	// Migrate persisted KV flows (missing pre-M1.2 mavlink-ingest and pre-alpha.13
	// graph-ingest/graph-index ports.outputs) while keeping the single started
	// cfgMgr running (never restarting cfgMgr or re-running file-to-KV arbitration).
	migratedBucket, migratedComponents, err := migratePersistedFlow(ctx, client, cfgMgr, baseCfg, opts.Overrides, opts.Version, opts.beforeMigrationRead, opts.beforeMigrationCreate, opts.beforeMigrationUpdate)
	if err != nil {
		return cleanup(fmt.Errorf("migrate persisted configuration: %w", err))
	}

	if opts.beforeOverrideSnapshot != nil {
		if err := opts.beforeOverrideSnapshot(ctx, client, cfgMgr); err != nil {
			return cleanup(fmt.Errorf("before override snapshot hook: %w", err))
		}
	}

	// Capture the effective configuration once after identity arbitration,
	// reconciling any migrated/adopted component keys against authoritative KV
	// revisions so watcher lag at the migrated revision is covered while any
	// delete or newer put occurring before snapshot capture is honored. Apply
	// process-only listener overrides and server version onto that detached copy
	// (docs/boot.md steps 4 and 8). Live cfgMgr stays untouched watching KV for
	// /health and /services while BootConfig feeds constructors.
	effectiveCfg := cfgMgr.GetConfig().Get()
	if len(migratedComponents) > 0 {
		if err := reconcileMigratedComponentsAtSnapshot(ctx, client, migratedBucket, effectiveCfg, migratedComponents); err != nil {
			return cleanup(fmt.Errorf("reconcile migrated configuration at snapshot: %w", err))
		}
	}
	if err := ApplyPortOverrides(effectiveCfg, opts.Overrides); err != nil {
		return cleanup(fmt.Errorf("apply process overrides after config arbitration: %w", err))
	}
	if opts.Version != "" {
		if err := setServerVersion(effectiveCfg, opts.Version); err != nil {
			return cleanup(fmt.Errorf("apply process overrides after config arbitration: %w", err))
		}
	}

	if opts.afterOverrideSnapshot != nil {
		if err := opts.afterOverrideSnapshot(ctx, client, cfgMgr); err != nil {
			return cleanup(fmt.Errorf("after override snapshot hook: %w", err))
		}
	}

	if _, err := ValidateOffline(effectiveCfg); err != nil {
		return cleanup(fmt.Errorf("validate effective configuration: %w", err))
	}
	if err := config.NewStreamsManager(client, logger).EnsureStreams(ctx, effectiveCfg); err != nil {
		return cleanup(fmt.Errorf("ensure JetStream streams: %w", err))
	}
	endpoints, err := ResolveEndpoints(effectiveCfg)
	if err != nil {
		return cleanup(fmt.Errorf("resolve effective endpoints: %w", err))
	}
	rt.endpoints = endpoints
	rt.platform = types.PlatformMeta{
		Org:      effectiveCfg.Platform.Org,
		Platform: effectiveCfg.Platform.ID,
	}

	if opts.afterEndpointSnapshot != nil {
		if err := opts.afterEndpointSnapshot(ctx, client, cfgMgr); err != nil {
			return cleanup(fmt.Errorf("after endpoint snapshot hook: %w", err))
		}
	}

	resolvedServices, err := service.ResolveServiceConfigs(effectiveCfg.Services)
	if err != nil {
		return cleanup(fmt.Errorf("resolve service configs: %w", err))
	}
	for name, svcCfg := range resolvedServices {
		if name != "service-manager" && svcCfg.Enabled {
			rt.serviceNames = append(rt.serviceNames, name)
		}
	}

	contracts := append([]projection.Contract(nil), opts.Contracts...)
	annContract := copvocab.AnnotationProjectionContract(rt.platform.Org, rt.platform.Platform)
	hasAnnContract := false
	for _, existing := range contracts {
		if existing.Name == annContract.Name {
			hasAnnContract = true
			break
		}
	}
	if !hasAnnContract {
		contracts = append(contracts, annContract)
	}
	if resolvedTAKCfg.Enabled {
		copContract := copvocab.ContactProjectionContract(rt.platform.Org, rt.platform.Platform)
		hasCOPContract := false
		for _, existing := range contracts {
			if existing.Name == copContract.Name {
				hasCOPContract = true
				break
			}
		}
		if !hasCOPContract {
			contracts = append(contracts, copContract)
		}
	}
	if len(contracts) > 0 {
		mutClient, err := service.WireGraphRuntime(ctx, client, logger, contracts...)
		if err != nil {
			return cleanup(fmt.Errorf("wire graph runtime: %w", err))
		}
		rt.mutations = mutClient
	} else if err := kvcatalog.EnsureCatalogRetentionClean(ctx, client, logger); err != nil {
		return cleanup(fmt.Errorf("ensure catalog retention clean: %w", err))
	}

	lcMgr := lifecycle.NewManager(client, logger)
	lcStore, err := control.NewLifecycleStore(lcMgr)
	if err != nil {
		return cleanup(fmt.Errorf("register uxs-command lifecycle workflow: %w", err))
	}
	mavBridge := runtimeMAVLinkBridge{comp: &rt.mavlinkIngest}
	ctrlSvc, err := control.NewService(control.Options{
		Org:      rt.platform.Org,
		Platform: rt.platform.Platform,
		Targets:  mavBridge,
		Sender:   mavBridge,
		Store:    lcStore,
		Logger:   logger,
		Now:      opts.Now,
	})
	if err != nil {
		return cleanup(fmt.Errorf("create control service: %w", err))
	}
	rt.controlService = ctrlSvc

	compReg := component.NewRegistry()
	if err := registerComponentsWithHook(compReg, func(c *mavlink.Component) {
		if opts.Now != nil {
			c.SetWallClock(opts.Now)
		}
		c.SetActuationFrameCallbacks(ctrlSvc.OnTransitionEvent, ctrlSvc.OnCommandAckFrame)
		rt.mavlinkIngest.Store(c)
	}); err != nil {
		return cleanup(err)
	}

	payloadReg, err := newHostPayloadRegistry()
	if err != nil {
		return cleanup(err)
	}
	if opts.RegisterPayloads != nil {
		if err := opts.RegisterPayloads(payloadReg); err != nil {
			return cleanup(fmt.Errorf("register payloads: %w", err))
		}
	}

	svcReg := service.NewServiceRegistry()
	if err := service.RegisterAll(svcReg); err != nil {
		return cleanup(fmt.Errorf("register framework services: %w", err))
	}

	uiDir := opts.UIDir
	if uiDir == "" {
		uiDir = defaultUIDir
	}

	copFeedsSvc, err := copfeeds.NewService(copfeeds.ServiceOptions{
		Org:          rt.platform.Org,
		Platform:     rt.platform.Platform,
		Feeds:        resolvedCOPFeeds,
		PublishBatch: client.PublishBatchToStream,
		Logger:       logger,
	})
	if err != nil {
		return cleanup(fmt.Errorf("create copfeeds service: %w", err))
	}
	rt.copFeedsService = copFeedsSvc

	takSvc, err := tak.NewService(tak.ServiceOptions{
		Org:          rt.platform.Org,
		Platform:     rt.platform.Platform,
		Config:       resolvedTAKCfg,
		PublishBatch: client.PublishBatchToStream,
		Mutations:    rt.mutations,
		Vehicles:     mavBridge,
		Logger:       logger,
		Now:          opts.Now,
	})
	if err != nil {
		return cleanup(fmt.Errorf("create tak service: %w", err))
	}
	rt.takService = takSvc

	copMCPSrv, err := copmcp.NewServer(copmcp.Options{
		Org:           rt.platform.Org,
		Platform:      rt.platform.Platform,
		Version:       opts.Version,
		GraphQL:       copmcp.NewHTTPGraphQLClient(endpoints.HTTPBaseURL+"/graph-gateway/graphql", nil),
		FeedStatuses:  buildHostFeedStatusProvider(copFeedsSvc, takSvc),
		PublishBatch:  client.PublishBatchToStream,
		Mutations:     rt.mutations,
		CopilotConfig: resolvedCopilotCfg,
		Logger:        logger,
		Now:           opts.Now,
	})
	if err != nil {
		return cleanup(fmt.Errorf("create copmcp server: %w", err))
	}
	rt.copMCPServer = copMCPSrv

	uiMiddleware, err := NewUIMiddleware(uiDir, rt.isUIAdmitted, WebSocketProxyRoutes{
		TelemetryWS:      endpoints.TelemetryWS,
		GraphWS:          endpoints.GraphWS,
		AllowedHosts:     opts.AllowedHosts,
		GraphSearch:      client.RequestClassified,
		Control:          ctrlSvc,
		COPMCP:           copMCPSrv,
		TilesDir:         opts.TilesDir,
		OGCSources:       opts.OGCSources,
		AllowLoopbackOGC: opts.AllowLoopbackUpstream,
		ShutdownCtx:      wsProxyCtx,
	})
	if err != nil {
		return cleanup(fmt.Errorf("configure UI/WebSocket middleware: %w", err))
	}

	svcMgr := service.NewServiceManager(svcReg)
	svcMgr.UseHTTPMiddleware(uiMiddleware)

	svcDeps := &service.Dependencies{
		NATSClient:        client,
		MetricsRegistry:   metricsRegistry,
		Logger:            logger,
		Platform:          rt.platform,
		Manager:           cfgMgr,
		BootConfig:        effectiveCfg.Clone(),
		ComponentRegistry: compReg,
		PayloadRegistry:   payloadReg,
	}
	if err := svcMgr.ConfigureFromServices(effectiveCfg.Services, svcDeps); err != nil {
		return cleanup(fmt.Errorf("configure services: %w", err))
	}
	rt.serviceManager.Store(svcMgr)

	if err := svcMgr.StartAll(ctx); err != nil {
		return cleanup(fmt.Errorf("start services: %w", err))
	}
	if err := ctrlSvc.Start(ctx); err != nil {
		return cleanup(fmt.Errorf("start control service: %w", err))
	}
	if err := copFeedsSvc.Start(ctx); err != nil {
		return cleanup(fmt.Errorf("start copfeeds service: %w", err))
	}
	if err := takSvc.Start(ctx); err != nil {
		return cleanup(fmt.Errorf("start tak service: %w", err))
	}
	rt.started.Store(true)
	_ = rt.checkLiveReadiness()
	return rt, nil
}

// StartEphemeral allocates free loopback TCP and UDP ports in 1024..65535 and
// starts Runtime, retrying up to maxAttempts when a concurrent process claims an
// ephemeral port between probing and bind. When opts.Overrides.MetricsPort is 0,
// services.metrics preserves the flow config's enabled state; when > 0, that port
// is excluded from the helper's ephemeral TCP port selection.
func StartEphemeral(ctx context.Context, opts Options, maxAttempts int) (*Runtime, error) {
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	excluded := ephemeralExcludedTCPPorts(opts.Overrides)
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		ports, err := allocateLoopbackPortsExcluding(3, excluded)
		if err != nil {
			return nil, err
		}
		tryOpts := opts
		if tryOpts.Overrides.BindHost == "" {
			tryOpts.Overrides.BindHost = "127.0.0.1"
		}
		tryOpts.Overrides.HTTPPort = ports[0]
		tryOpts.Overrides.TelemetryWSPort = ports[1]
		tryOpts.Overrides.GraphWSPort = ports[2]
		if tryOpts.Overrides.MAVLinkUDPPort == 0 {
			udpPorts, udpErr := AllocateLoopbackUDPPorts(1)
			if udpErr != nil {
				return nil, udpErr
			}
			tryOpts.Overrides.MAVLinkUDPPort = udpPorts[0]
		}
		rt, err := Start(ctx, tryOpts)
		if err == nil {
			return rt, nil
		}
		lastErr = err
		if !errors.Is(err, syscall.EADDRINUSE) && !strings.Contains(err.Error(), "address already in use") {
			return nil, err
		}
	}
	return nil, lastErr
}

func ephemeralExcludedTCPPorts(ov PortOverrides) map[int]struct{} {
	if ov.MetricsPort <= 0 {
		return nil
	}
	return map[int]struct{}{ov.MetricsPort: {}}
}

// AllocateLoopbackPorts reserves count distinct free loopback TCP ports in
// 1024..65535 simultaneously before releasing them.
func AllocateLoopbackPorts(count int) ([]int, error) {
	return allocateLoopbackPortsExcluding(count, nil)
}

func allocateLoopbackPortsExcluding(count int, excluded map[int]struct{}) ([]int, error) {
	return selectDistinctPorts(count, excluded, func() (func(), int, error) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, 0, fmt.Errorf("allocate loopback port: %w", err)
		}
		addr, ok := ln.Addr().(*net.TCPAddr)
		if !ok {
			_ = ln.Close()
			return nil, 0, fmt.Errorf("allocated port has non-TCP address: %v", ln.Addr())
		}
		return func() { _ = ln.Close() }, addr.Port, nil
	})
}

func selectDistinctPorts(count int, excluded map[int]struct{}, probe func() (func(), int, error)) ([]int, error) {
	if count <= 0 {
		return nil, errors.New("port count must be positive")
	}
	maxProbes := count + len(excluded) + 8
	closers := make([]func(), 0, count+len(excluded))
	defer func() {
		for _, closeFn := range closers {
			if closeFn != nil {
				closeFn()
			}
		}
	}()
	seen := make(map[int]struct{}, count)
	ports := make([]int, 0, count)
	for range maxProbes {
		if len(ports) == count {
			break
		}
		closeFn, port, err := probe()
		if err != nil {
			return nil, err
		}
		if closeFn != nil {
			closers = append(closers, closeFn)
		}
		if port < minUserPort || port > maxUserPort {
			return nil, fmt.Errorf("allocated port out of user range: %d", port)
		}
		if _, skip := excluded[port]; skip {
			continue
		}
		if _, dup := seen[port]; dup {
			continue
		}
		seen[port] = struct{}{}
		ports = append(ports, port)
	}
	if len(ports) < count {
		return nil, fmt.Errorf("allocate loopback ports: got %d non-excluded ports after %d probes, want %d", len(ports), maxProbes, count)
	}
	return ports, nil
}

// AllocateLoopbackUDPPorts reserves count distinct free loopback UDP ports in
// 1024..65535 simultaneously before releasing them.
func AllocateLoopbackUDPPorts(count int) ([]int, error) {
	if count <= 0 {
		return nil, errors.New("UDP port count must be positive")
	}
	conns := make([]*net.UDPConn, 0, count)
	defer func() {
		for _, conn := range conns {
			_ = conn.Close()
		}
	}()
	ports := make([]int, 0, count)
	for range count {
		conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			return nil, fmt.Errorf("allocate loopback UDP port: %w", err)
		}
		conns = append(conns, conn)
		addr, ok := conn.LocalAddr().(*net.UDPAddr)
		if !ok || addr.Port < minUserPort || addr.Port > maxUserPort {
			return nil, fmt.Errorf("allocated UDP port out of user range: %v", conn.LocalAddr())
		}
		ports = append(ports, addr.Port)
	}
	return ports, nil
}

// Endpoints returns the resolved HTTP, WebSocket, and MAVLink UDP endpoints of the started runtime.
func (rt *Runtime) Endpoints() ResolvedEndpoints { return rt.endpoints }

// MAVLinkIngest returns the active mavlink-ingest Component instance, or nil when disabled/stopped.
func (rt *Runtime) MAVLinkIngest() *mavlink.Component { return rt.mavlinkIngest.Load() }

// ControlService returns the active UXS actuation/teleop control service.
func (rt *Runtime) ControlService() *control.Service { return rt.controlService }

// COPFeedsService returns the active multi-source COP edge feeds service.
func (rt *Runtime) COPFeedsService() *copfeeds.Service { return rt.copFeedsService }

// TAKService returns the outbound mTLS TAK client service (disabled by default).
func (rt *Runtime) TAKService() *tak.Service { return rt.takService }

// COPMCPServer returns the firewalled MCP COP analyst, viewport director,
// annotation CRUD, and optional Copilot session broker server.
func (rt *Runtime) COPMCPServer() *copmcp.Server { return rt.copMCPServer }

// ValidateCopilotConfig loads an optional Copilot JSON config file and
// validates it offline without dialing any network endpoints.
func ValidateCopilotConfig(copilotConfigPath string, override *copmcp.CopilotConfig) (copmcp.CopilotConfig, error) {
	trimmed := strings.TrimSpace(copilotConfigPath)
	if trimmed != "" && override != nil {
		return copmcp.CopilotConfig{}, errors.New("host: specify either CopilotConfigPath or CopilotConfig, not both")
	}
	var cfg copmcp.CopilotConfig
	if trimmed != "" {
		loaded, err := copmcp.LoadCopilotConfigFile(trimmed)
		if err != nil {
			return copmcp.CopilotConfig{}, err
		}
		cfg = loaded
	} else if override != nil {
		cfg = *override
	}
	if _, err := cfg.Validate(); err != nil {
		return copmcp.CopilotConfig{}, err
	}
	return cfg, nil
}

func buildHostFeedStatusProvider(copFeedsSvc *copfeeds.Service, takSvc *tak.Service) copmcp.FeedStatusProvider {
	return func(now time.Time) []copmcp.FeedStatus {
		var out []copmcp.FeedStatus
		if copFeedsSvc != nil {
			for _, f := range copFeedsSvc.FeedStatuses(now) {
				out = append(out, copmcp.FeedStatus{
					ID:           f.ID,
					Type:         f.Type,
					Provider:     f.Provider,
					Status:       f.Status,
					LastPollAt:   f.LastPollAt,
					LastError:    f.LastError,
					ContactCount: f.ContactCount,
					TTLSec:       f.TTLSec,
				})
			}
		}
		if len(out) == 0 {
			out = append(out, copmcp.FeedStatus{
				ID:     "cop-feeds",
				Type:   "multi-source",
				Status: "unconfigured",
			})
		}
		if takSvc != nil {
			snap := takSvc.StatusSnapshot()
			out = append(out, copmcp.FeedStatus{
				ID:           "tak",
				Type:         "tak",
				Provider:     snap.Network,
				Status:       snap.Status,
				ContactCount: snap.ContactsActive,
			})
		}
		return out
	}
}

// ValidateTAKConfig loads an optional TAK JSON config file and validates the
// resulting TAK client configuration offline (without dialing TCP) before any
// listeners or NATS directories start.
func ValidateTAKConfig(takConfigPath string, override *tak.Config) (tak.Config, error) {
	trimmed := strings.TrimSpace(takConfigPath)
	if trimmed != "" && override != nil {
		return tak.Config{}, errors.New("host: specify either TAKConfigPath or TAKConfig, not both")
	}
	var cfg tak.Config
	if trimmed != "" {
		loaded, err := tak.LoadConfigFile(trimmed)
		if err != nil {
			return tak.Config{}, err
		}
		cfg = loaded
	} else if override != nil {
		cfg = *override
	}
	if _, err := cfg.Validate(); err != nil {
		return tak.Config{}, err
	}
	return cfg, nil
}

// ValidateCOPFeeds loads optional copFeedsPath and validates the combined COP
// feed configurations offline before any listeners or NATS directories start.
func ValidateCOPFeeds(copFeedsPath string, extra []copfeeds.FeedConfig) ([]copfeeds.FeedConfig, error) {
	var combined []copfeeds.FeedConfig
	if strings.TrimSpace(copFeedsPath) != "" {
		loaded, err := copfeeds.LoadConfigFile(copFeedsPath)
		if err != nil {
			return nil, err
		}
		combined = append(combined, loaded.Feeds...)
	}
	combined = append(combined, extra...)
	if err := copfeeds.ValidateConfig(copfeeds.Config{Feeds: combined}); err != nil {
		return nil, err
	}
	return combined, nil
}

// NATSURL returns the active NATS client URL with any credentials redacted.
func (rt *Runtime) NATSURL() string { return rt.natsURL }

// NATSClient returns the connected SemEngine NATS client.
func (rt *Runtime) NATSClient() *natsclient.Client { return rt.natsClient }

// Platform returns the effective authority identity minted by ConfigManager.
func (rt *Runtime) Platform() types.PlatformMeta { return rt.platform }

type runtimeMAVLinkBridge struct {
	comp *atomic.Pointer[mavlink.Component]
}

var (
	_ control.TargetSource        = runtimeMAVLinkBridge{}
	_ control.ObservationResolver = runtimeMAVLinkBridge{}
	_ control.FrameSender         = runtimeMAVLinkBridge{}
	_ tak.VehicleSource           = runtimeMAVLinkBridge{}
)

func (b runtimeMAVLinkBridge) ActuationTarget(sysid uint8) (mavlink.ActuationTarget, bool) {
	if b.comp == nil {
		return mavlink.ActuationTarget{}, false
	}
	c := b.comp.Load()
	if c == nil {
		return mavlink.ActuationTarget{}, false
	}
	return c.ActuationTarget(sysid)
}

func (b runtimeMAVLinkBridge) ResolveObservation(sysid uint8, obsRev, authorityEpoch uint64, observedMs int64) (uint64, bool) {
	if b.comp == nil {
		return 0, false
	}
	c := b.comp.Load()
	if c == nil {
		return 0, false
	}
	return c.ResolveObservation(sysid, obsRev, authorityEpoch, observedMs)
}

func (b runtimeMAVLinkBridge) SendFrame(frame mavcodec.Frame, peer netip.AddrPort) error {
	if b.comp == nil {
		return errors.New("mavlink-ingest component is unavailable")
	}
	c := b.comp.Load()
	if c == nil {
		return errors.New("mavlink-ingest component is unavailable")
	}
	return c.SendFrame(frame, peer)
}

func (b runtimeMAVLinkBridge) ShareCandidate(sysid uint8) (tak.ShareCandidate, bool) {
	if b.comp == nil {
		return tak.ShareCandidate{}, false
	}
	c := b.comp.Load()
	if c == nil {
		return tak.ShareCandidate{}, false
	}
	snap, timeout, ok := c.ShareSnapshot(sysid)
	if !ok {
		return tak.ShareCandidate{}, false
	}
	return tak.ShareCandidateFromSnapshot(snap, timeout), true
}

// IsReady reports whether all composed SemEngine services and SKG/WebSocket
// components currently satisfy ADR-109 readiness and shutdown has not begun.
func (rt *Runtime) IsReady() bool {
	return rt.checkLiveReadiness()
}

// WaitReady blocks until IsReady reports true, Stop begins, or ctx ends.
func (rt *Runtime) WaitReady(ctx context.Context) error {
	if ctx == nil {
		return errors.New("host: nil context")
	}
	if rt.IsReady() {
		return nil
	}
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if rt.stopping.Load() {
			return errors.New("host: runtime stopped before becoming ready")
		}
		if rt.IsReady() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (rt *Runtime) isUIAdmitted() bool {
	if rt.stopping.Load() {
		return false
	}
	if rt.initialReady.Load() {
		return true
	}
	return rt.checkLiveReadiness()
}

func (rt *Runtime) checkLiveReadiness() bool {
	if !rt.started.Load() || rt.stopping.Load() {
		return false
	}
	if hookPtr := rt.onReadinessCheck.Load(); hookPtr != nil && *hookPtr != nil {
		(*hookPtr)()
	}
	svcMgr := rt.serviceManager.Load()
	if svcMgr == nil {
		return false
	}
	for _, name := range rt.serviceNames {
		svc, ok := svcMgr.GetService(name)
		if !ok || svc.Status() != service.StatusRunning || !svc.IsHealthy() {
			return false
		}
	}
	cmSvc, ok := svcMgr.GetService("component-manager")
	if !ok {
		return false
	}
	cm, ok := cmSvc.(*service.ComponentManager)
	if !ok {
		return false
	}
	for _, status := range cm.GetComponentHealth() {
		if !status.Healthy {
			return false
		}
	}
	if rt.stopping.Load() {
		return false
	}
	rt.initialReady.Store(true)
	return true
}

// Stop shuts down ControlService, ServiceManager, ConfigManager, the NATS client,
// and any embedded NATS server in reverse boot order. It is idempotent once nil is returned.
func (rt *Runtime) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	rt.stopping.Store(true)
	rt.initialReady.Store(false)
	if rt.wsProxyCancel != nil {
		rt.wsProxyCancel()
	}

	rt.stopMu.Lock()
	defer rt.stopMu.Unlock()
	if rt.closed {
		return nil
	}

	var errs []error
	if rt.takService != nil {
		if err := rt.takService.Stop(ctx); err != nil {
			errs = append(errs, fmt.Errorf("stop tak service: %w", err))
		} else {
			rt.takService = nil
		}
	}
	if rt.copFeedsService != nil {
		if err := rt.copFeedsService.Stop(ctx); err != nil {
			errs = append(errs, fmt.Errorf("stop copfeeds service: %w", err))
		} else {
			rt.copFeedsService = nil
		}
	}
	if rt.controlService != nil {
		if err := rt.controlService.Stop(ctx); err != nil {
			errs = append(errs, fmt.Errorf("stop control service: %w", err))
		} else {
			rt.controlService = nil
		}
	}
	if svcMgr := rt.serviceManager.Load(); svcMgr != nil {
		if err := svcMgr.StopAll(ctx); err != nil {
			errs = append(errs, fmt.Errorf("stop service manager: %w", err))
		} else {
			rt.mavlinkIngest.Store(nil)
			rt.serviceManager.Store(nil)
		}
	}
	if rt.configManager != nil {
		if err := rt.configManager.Stop(ctx); err != nil {
			errs = append(errs, fmt.Errorf("stop config manager: %w", err))
		} else {
			rt.configManager = nil
		}
	}
	if rt.natsClient != nil {
		if err := rt.natsClient.Close(ctx); err != nil {
			errs = append(errs, fmt.Errorf("close NATS client: %w", err))
		} else {
			rt.natsClient = nil
		}
	}
	if rt.natsServer != nil {
		done := make(chan struct{})
		srv := rt.natsServer
		go func() {
			srv.Shutdown()
			srv.WaitForShutdown()
			close(done)
		}()
		select {
		case <-done:
			rt.natsServer = nil
		case <-ctx.Done():
			errs = append(errs, fmt.Errorf("wait for embedded NATS shutdown: %w", ctx.Err()))
		}
	}

	if len(errs) == 0 {
		rt.closed = true
	}
	return errors.Join(errs...)
}

func startEmbeddedNATS(ctx context.Context, storeDir string) (*natsserver.Server, error) {
	srv, err := natsserver.NewServer(&natsserver.Options{
		Host:       "127.0.0.1",
		Port:       -1,
		NoLog:      true,
		NoSigs:     true,
		JetStream:  true,
		StoreDir:   storeDir,
		MaxPending: embeddedNATSMaxPending,
	})
	if err != nil {
		return nil, fmt.Errorf("configure embedded NATS server: %w", err)
	}
	srv.Start()

	deadline := embeddedNATSReadyBound
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl); rem > 0 && rem < deadline {
			deadline = rem
		}
	}
	if !srv.ReadyForConnections(deadline) {
		srv.Shutdown()
		srv.WaitForShutdown()
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("embedded NATS canceled during startup: %w", err)
		}
		return nil, errors.New("embedded NATS server did not become ready within deadline")
	}
	return srv, nil
}

func openNATSClient(ctx context.Context, rawURL string, logger *slog.Logger, secrets []string, metrics *metric.MetricsRegistry) (*natsclient.Client, error) {
	opts := []natsclient.ClientOption{
		natsclient.WithLogger(logger),
	}
	if metrics != nil {
		opts = append(opts, natsclient.WithMetrics(metrics))
	}
	client, err := natsclient.NewClient(rawURL, opts...)
	if err != nil {
		return nil, fmt.Errorf("create NATS client: %w", scrubSecretsError(err, secrets))
	}
	if err := client.Connect(ctx); err != nil {
		_ = client.Close(ctx)
		return nil, fmt.Errorf("connect NATS client: %w", scrubSecretsError(err, secrets))
	}
	waitCtx, cancel := context.WithTimeout(ctx, natsConnectBound)
	defer cancel()
	if err := client.WaitForConnection(waitCtx); err != nil {
		_ = client.Close(ctx)
		return nil, fmt.Errorf("wait for NATS connection: %w", scrubSecretsError(err, secrets))
	}
	return client, nil
}

func scrubSecretsError(err error, secrets []string) error {
	if err == nil || len(secrets) == 0 {
		return err
	}
	msg := err.Error()
	scrubbed := scrubStringSecrets(msg, secrets)
	if scrubbed == msg {
		return err
	}
	return errors.New(scrubbed)
}

func scrubStringSecrets(s string, secrets []string) string {
	out := s
	for _, secret := range secrets {
		if secret == "" || !strings.Contains(out, secret) {
			continue
		}
		if strings.Contains(secret, "://") || strings.Contains(secret, "@") {
			out = strings.ReplaceAll(out, secret, RedactNATSURL(secret))
		} else {
			out = strings.ReplaceAll(out, secret, "<redacted>")
		}
	}
	return out
}

type redactingSlogHandler struct {
	inner   slog.Handler
	secrets []string
}

func newRedactingLogger(base *slog.Logger, secrets []string) *slog.Logger {
	if base == nil {
		base = slog.Default()
	}
	return slog.New(&redactingSlogHandler{
		inner:   base.Handler(),
		secrets: secrets,
	})
}

func (h *redactingSlogHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

func (h *redactingSlogHandler) Handle(ctx context.Context, rec slog.Record) error {
	clean := slog.NewRecord(rec.Time, rec.Level, scrubStringSecrets(rec.Message, h.secrets), rec.PC)
	rec.Attrs(func(a slog.Attr) bool {
		clean.AddAttrs(h.scrubAttr(a))
		return true
	})
	return h.inner.Handle(ctx, clean)
}

func (h *redactingSlogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	cleaned := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		cleaned[i] = h.scrubAttr(a)
	}
	return &redactingSlogHandler{
		inner:   h.inner.WithAttrs(cleaned),
		secrets: h.secrets,
	}
}

func (h *redactingSlogHandler) WithGroup(name string) slog.Handler {
	return &redactingSlogHandler{
		inner:   h.inner.WithGroup(name),
		secrets: h.secrets,
	}
}

func (h *redactingSlogHandler) scrubAttr(a slog.Attr) slog.Attr {
	val := a.Value.Resolve()
	switch val.Kind() {
	case slog.KindString:
		s := val.String()
		switch strings.ToLower(a.Key) {
		case "urls", "url", "nats":
			s = RedactNATSURL(s)
		}
		return slog.String(a.Key, scrubStringSecrets(s, h.secrets))
	case slog.KindGroup:
		group := val.Group()
		cleaned := make([]any, len(group))
		for i, ga := range group {
			cleaned[i] = h.scrubAttr(ga)
		}
		return slog.Group(a.Key, cleaned...)
	case slog.KindAny:
		if errVal, ok := val.Any().(error); ok && errVal != nil {
			return slog.Any(a.Key, scrubSecretsError(errVal, h.secrets))
		}
	}
	return a
}

func setServerVersion(cfg *config.Config, ver string) error {
	if cfg == nil {
		return errors.New("host: nil configuration")
	}
	if cfg.Services == nil {
		cfg.Services = make(types.ServiceConfigs)
	}
	svc, exists := cfg.Services["service-manager"]
	parsed := map[string]any{}
	if exists && !isEmptyOrNullJSON(svc.Config) {
		if err := json.Unmarshal(svc.Config, &parsed); err != nil {
			return fmt.Errorf("decode service-manager config: %w", err)
		}
		if parsed == nil {
			parsed = map[string]any{}
		}
	}
	if rawInfo, hasInfo := parsed["server_info"]; hasInfo && rawInfo != nil {
		infoMap, ok := rawInfo.(map[string]any)
		if !ok {
			return errors.New("service-manager.server_info must be a JSON object")
		}
		infoMap["version"] = ver
		parsed["server_info"] = infoMap
	} else {
		parsed["server_info"] = map[string]any{"version": ver}
	}
	if !exists {
		svc.Enabled = true
	}
	encoded, err := json.Marshal(parsed)
	if err != nil {
		return err
	}
	svc.Config = encoded
	cfg.Services["service-manager"] = svc
	return nil
}

type kvMigrationKind uint8

const (
	kvMigrationCreate kvMigrationKind = iota
	kvMigrationUpdate
)

type pendingKVMigrationOp struct {
	kind     kvMigrationKind
	name     string
	kvKey    string
	revision uint64
	raw      []byte
	comp     types.ComponentConfig
}

type migratedKVComponent struct {
	kvKey    string
	revision uint64
	comp     types.ComponentConfig
}

func reconcileMigratedComponentsAtSnapshot(
	ctx context.Context,
	client *natsclient.Client,
	bucketName string,
	effectiveCfg *config.Config,
	migrated map[string]migratedKVComponent,
) error {
	js, err := client.JetStream()
	if err != nil {
		return fmt.Errorf("acquire JetStream for snapshot reconciliation: %w", err)
	}
	kv, err := js.KeyValue(ctx, bucketName)
	if err != nil {
		return fmt.Errorf("open config bucket %q for snapshot reconciliation: %w", bucketName, err)
	}
	for _, name := range slices.Sorted(maps.Keys(migrated)) {
		rec := migrated[name]
		entry, getErr := kv.Get(ctx, rec.kvKey)
		if getErr != nil {
			if errors.Is(getErr, jetstream.ErrKeyNotFound) {
				if effectiveCfg.Components != nil {
					delete(effectiveCfg.Components, name)
				}
				continue
			}
			return fmt.Errorf("read %s at snapshot capture: %w", name, getErr)
		}
		if effectiveCfg.Components == nil {
			effectiveCfg.Components = make(config.ComponentConfigs, len(migrated))
		}
		if entry.Revision() == rec.revision {
			effectiveCfg.Components[name] = rec.comp
			continue
		}
		// Authoritative KV moved past the migrated revision before snapshot
		// capture; honor the newer operator Put instead of overwriting it with
		// the earlier migrated component.
		var latest types.ComponentConfig
		if uErr := json.Unmarshal(entry.Value(), &latest); uErr != nil {
			return fmt.Errorf("decode newer %s component (rev %d) at snapshot capture: %w", name, entry.Revision(), uErr)
		}
		effectiveCfg.Components[name] = latest
	}
	return nil
}

func migratePersistedFlow(
	ctx context.Context,
	client *natsclient.Client,
	cfgMgr *config.Manager,
	baseCfg *config.Config,
	overrides PortOverrides,
	version string,
	beforeRead func(ctx context.Context, client *natsclient.Client) error,
	beforeCreate func(ctx context.Context, client *natsclient.Client) error,
	beforeUpdate func(ctx context.Context, client *natsclient.Client, componentName string) error,
) (string, map[string]migratedKVComponent, error) {
	if client == nil || cfgMgr == nil || baseCfg == nil {
		return "", nil, errors.New("host: nil NATS client, config manager, or base configuration")
	}
	current := cfgMgr.GetConfig().Get()
	_, hasMAVLink := current.Components[MAVLinkIngestComponent]
	needMAVLink := !hasMAVLink

	var legacyGraphNames []string
	for _, name := range slices.Sorted(maps.Keys(current.Components)) {
		if _, changed, err := stripLegacyGraphOutputs(current.Components[name]); err != nil {
			return "", nil, fmt.Errorf("inspect %s for legacy outputs: %w", name, err)
		} else if changed {
			legacyGraphNames = append(legacyGraphNames, name)
		}
	}
	if !needMAVLink && len(legacyGraphNames) == 0 {
		return "", nil, nil
	}

	var mavComp types.ComponentConfig
	if needMAVLink {
		var ok bool
		mavComp, ok = baseCfg.Clone().Components[MAVLinkIngestComponent]
		if !ok {
			return "", nil, fmt.Errorf("base configuration missing %q", MAVLinkIngestComponent)
		}
	}

	js, err := client.JetStream()
	if err != nil {
		return "", nil, fmt.Errorf("acquire JetStream for config migration: %w", err)
	}
	bucketName, err := config.BucketName(baseCfg.Platform.Org, baseCfg.Platform.ID)
	if err != nil {
		return "", nil, fmt.Errorf("resolve config bucket name: %w", err)
	}
	kv, err := js.KeyValue(ctx, bucketName)
	if err != nil {
		return "", nil, fmt.Errorf("open config bucket %q: %w", bucketName, err)
	}

	if beforeRead != nil {
		if err := beforeRead(ctx, client); err != nil {
			return "", nil, err
		}
	}

	// Derive each legacy graph component patch from the exact KV entry revision
	// we are about to validate and CAS-update (preserving unrelated envelope
	// members and exact integer JSON representation), then validate the whole
	// candidate before writing any key so corrupt or foreign KV stores fail
	// closed untouched.
	candidate := current.Clone()
	if candidate.Components == nil {
		candidate.Components = make(config.ComponentConfigs)
	}

	ops := make([]pendingKVMigrationOp, 0, len(legacyGraphNames)+1)
	migrated := make(map[string]migratedKVComponent, len(legacyGraphNames)+1)

	if needMAVLink {
		rawComp, mErr := json.Marshal(mavComp)
		if mErr != nil {
			return "", nil, fmt.Errorf("encode %s component config: %w", MAVLinkIngestComponent, mErr)
		}
		candidate.Components[MAVLinkIngestComponent] = mavComp
		ops = append(ops, pendingKVMigrationOp{
			kind:  kvMigrationCreate,
			name:  MAVLinkIngestComponent,
			kvKey: "components." + MAVLinkIngestComponent,
			raw:   rawComp,
			comp:  mavComp,
		})
	}

	for _, name := range legacyGraphNames {
		kvKey := "components." + name
		entry, getErr := kv.Get(ctx, kvKey)
		if getErr != nil {
			return "", nil, fmt.Errorf("read %s component for migration: %w", name, getErr)
		}
		patchedRaw, cleaned, changed, patchErr := patchLegacyGraphOutputsEnvelope(entry.Value())
		if patchErr != nil {
			return "", nil, fmt.Errorf("patch legacy outputs for %s: %w", name, patchErr)
		}
		candidate.Components[name] = cleaned
		if changed {
			ops = append(ops, pendingKVMigrationOp{
				kind:     kvMigrationUpdate,
				name:     name,
				kvKey:    kvKey,
				revision: entry.Revision(),
				raw:      patchedRaw,
				comp:     cleaned,
			})
		} else {
			migrated[name] = migratedKVComponent{
				kvKey:    kvKey,
				revision: entry.Revision(),
				comp:     cleaned,
			}
		}
	}

	if err := validateMigrationCandidate(candidate, overrides, version); err != nil {
		return "", nil, err
	}

	// Execute all planned writes (create + updates) in strict sorted key order
	// and stop subsequent writes on any conflict.
	slices.SortFunc(ops, func(a, b pendingKVMigrationOp) int {
		return cmp.Compare(a.kvKey, b.kvKey)
	})

	for _, op := range ops {
		switch op.kind {
		case kvMigrationCreate:
			if beforeCreate != nil {
				if err := beforeCreate(ctx, client); err != nil {
					return "", nil, err
				}
			}
			rev, createErr := kv.Create(ctx, op.kvKey, op.raw)
			if createErr == nil {
				migrated[op.name] = migratedKVComponent{
					kvKey:    op.kvKey,
					revision: rev,
					comp:     op.comp,
				}
				continue
			}
			if !errors.Is(createErr, jetstream.ErrKeyExists) {
				return "", nil, fmt.Errorf("conditionally create %s component during upgrade: %w", op.name, createErr)
			}
			// Mixed migrations (more than one planned KV write) stop immediately
			// on create conflict so no subsequent key is mutated against a stale
			// candidate and the competing winner survives untouched.
			if len(ops) > 1 {
				return "", nil, fmt.Errorf("create %s component conflicted with concurrent write during mixed upgrade: %w", op.name, createErr)
			}
			// Create-only migration preserves valid concurrent-winner adoption:
			// fetch and validate the winner against the already-reconciled
			// candidate (which includes any graph components cleaned concurrently
			// between the initial scan and per-key KV read).
			winnerEntry, getErr := kv.Get(ctx, op.kvKey)
			if getErr != nil {
				return "", nil, fmt.Errorf("read concurrent %s winner during upgrade: %w", op.name, getErr)
			}
			var winnerComp types.ComponentConfig
			if uErr := json.Unmarshal(winnerEntry.Value(), &winnerComp); uErr != nil {
				return "", nil, fmt.Errorf("decode concurrent %s winner during upgrade: %w", op.name, uErr)
			}
			winnerCandidate := candidate.Clone()
			if winnerCandidate.Components == nil {
				winnerCandidate.Components = make(config.ComponentConfigs)
			}
			winnerCandidate.Components[op.name] = winnerComp
			if err := validateMigrationCandidate(winnerCandidate, overrides, version); err != nil {
				return "", nil, fmt.Errorf("validate concurrent %s winner during upgrade: %w", op.name, err)
			}
			migrated[op.name] = migratedKVComponent{
				kvKey:    op.kvKey,
				revision: winnerEntry.Revision(),
				comp:     winnerComp,
			}

		case kvMigrationUpdate:
			if beforeUpdate != nil {
				if err := beforeUpdate(ctx, client, op.name); err != nil {
					return "", nil, err
				}
			}
			rev, updateErr := kv.Update(ctx, op.kvKey, op.raw, op.revision)
			if updateErr != nil {
				return "", nil, fmt.Errorf("cas update %s component (rev %d) during upgrade: %w", op.name, op.revision, updateErr)
			}
			migrated[op.name] = migratedKVComponent{
				kvKey:    op.kvKey,
				revision: rev,
				comp:     op.comp,
			}
		}
	}
	return bucketName, migrated, nil
}

func validateMigrationCandidate(candidate *config.Config, overrides PortOverrides, version string) error {
	check := candidate.Clone()
	if err := ApplyPortOverrides(check, overrides); err != nil {
		return err
	}
	if version != "" {
		if err := setServerVersion(check, version); err != nil {
			return err
		}
	}
	_, err := ValidateOffline(check)
	return err
}
