package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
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
	ConfigPath               string
	DataDir                  string
	NATSURL                  string
	UIDir                    string
	TilesDir                 string
	OGCSources               []OGCSourceConfig
	COPFeedsPath             string
	COPFeeds                 []copfeeds.FeedConfig
	TAKConfigPath            string
	TAKConfig                *tak.Config
	CopilotConfigPath        string
	CopilotConfig            *copmcp.CopilotConfig
	VideoConfigPath          string
	VideoConfigFileSet       bool
	MAVLinkSigningKeyFile    string
	MAVLinkSigningKeyFileSet bool
	AllowedHosts             []string
	AllowLoopbackUpstream    bool
	Version                  string
	Overrides                PortOverrides
	Logger                   *slog.Logger
	Now                      func() time.Time
	MonoNow                  func() time.Time
	RegisterPayloads         func(*payloadregistry.Registry) error
	Contracts                []projection.Contract
	beforeOverrideSnapshot   func(ctx context.Context, client *natsclient.Client, cfgMgr *config.Manager) error
	afterOverrideSnapshot    func(ctx context.Context, client *natsclient.Client, cfgMgr *config.Manager) error
	afterEndpointSnapshot    func(ctx context.Context, client *natsclient.Client, cfgMgr *config.Manager) error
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
	resolvedVideoCfg, err := loadVideoConfig(
		opts.VideoConfigPath,
		opts.VideoConfigFileSet,
		prepared.Effective.Platform.Org,
		prepared.Effective.Platform.ID,
	)
	if err != nil {
		return nil, err
	}
	signingKey, err := ValidateMAVLinkSigningKeyFileFlag(opts.MAVLinkSigningKeyFile, opts.MAVLinkSigningKeyFileSet)
	if err != nil {
		return nil, err
	}
	if err := ValidateAllowedHosts(opts.AllowedHosts); err != nil {
		return nil, err
	}
	baseCfg := prepared.Base

	dataDir := opts.DataDir
	if dataDir == "" {
		dataDir = defaultDataDir
	}
	var watermarkStore *mavlink.SigningWatermarkStore
	if !signingKey.IsZero() {
		watermarkStore, err = mavlink.OpenSigningWatermarkStore(filepath.Join(dataDir, mavlink.DefaultSigningWatermarkFilename))
		if err != nil {
			return nil, err
		}
	}

	wsProxyCtx, wsProxyCancel := context.WithCancel(context.Background())
	rt := &Runtime{wsProxyCancel: wsProxyCancel}
	cleanup := func(cause error) (*Runtime, error) {
		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = rt.Stop(stopCtx)
		return nil, cause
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
	secrets = append(secrets, signingKey.SecretStrings()...)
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

	if opts.beforeOverrideSnapshot != nil {
		if err := opts.beforeOverrideSnapshot(ctx, client, cfgMgr); err != nil {
			return cleanup(fmt.Errorf("before override snapshot hook: %w", err))
		}
	}

	// Capture the effective configuration once after identity arbitration and
	// apply process-only listener overrides and server version onto that
	// detached copy (docs/boot.md steps 4 and 8). Live cfgMgr stays untouched
	// watching KV for /health and /services while BootConfig feeds constructors.
	effectiveCfg := cfgMgr.GetConfig().Get()
	if err := ApplyPortOverrides(effectiveCfg, opts.Overrides); err != nil {
		return cleanup(fmt.Errorf("apply process overrides after config arbitration: %w", err))
	}
	if err := applyDefaultHTTPHost(effectiveCfg); err != nil {
		return cleanup(fmt.Errorf("apply default service-manager http_host after config arbitration: %w", err))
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
	if err := resolvedVideoCfg.verifyPlatform(rt.platform.Org, rt.platform.Platform); err != nil {
		return cleanup(err)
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
	monoNow := opts.MonoNow
	if monoNow == nil {
		monoNow = time.Now
	}
	ctrlSvc, err := control.NewService(control.Options{
		Org:      rt.platform.Org,
		Platform: rt.platform.Platform,
		Targets:  mavBridge,
		Sender:   mavBridge,
		Store:    lcStore,
		Logger:   logger,
		Now:      opts.Now,
		MonoNow:  monoNow,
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
		if opts.MonoNow != nil {
			c.SetMonoClock(opts.MonoNow)
		}
		if !signingKey.IsZero() {
			if err := c.ConfigureSigning(mavlink.SigningConfig{
				Key:      signingKey,
				LinkID:   c.SigningLinkID(),
				GCSSysID: c.GCSSysID(),
				Store:    watermarkStore,
			}); err != nil {
				logger.Error("configure mavlink signing failed", slog.Any("error", err))
			}
		}
		c.SetActuationKeyCallbacks(ctrlSvc.OnTransitionEvent, ctrlSvc.OnKeyCommandAckFrame, ctrlSvc.OnSessionEvicted)
		c.SetMissionReplyCallback(ctrlSvc.OnMissionReplyFrame)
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
		Video:            resolvedVideoCfg,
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

// StartEphemeral allocates free TCP and UDP ports in 1024..65535 for any
// unspecified (0) listener overrides and starts Runtime, retrying up to
// maxAttempts when a concurrent process claims an auto-allocated port between
// probing and bind. Explicit caller-pinned ports (> 0) are preserved, excluded
// from auto-allocation, and never masked by retry on EADDRINUSE. When
// opts.Overrides.MetricsPort is 0, services.metrics preserves the flow config's
// enabled state; when > 0, that port is excluded from ephemeral TCP selection.
func StartEphemeral(ctx context.Context, opts Options, maxAttempts int) (*Runtime, error) {
	return startEphemeralWith(ctx, opts, maxAttempts, allocateLoopbackPortsExcluding, AllocateLoopbackUDPPorts, Start)
}

func startEphemeralWith(
	ctx context.Context,
	opts Options,
	maxAttempts int,
	allocTCP func(int, map[int]struct{}) ([]int, error),
	allocUDP func(int) ([]int, error),
	startFn func(context.Context, Options) (*Runtime, error),
) (*Runtime, error) {
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	excluded := ephemeralExcludedTCPPorts(opts.Overrides)
	needHTTP := opts.Overrides.HTTPPort == 0
	needTelWS := opts.Overrides.TelemetryWSPort == 0
	needGraphWS := opts.Overrides.GraphWSPort == 0
	needUDP := opts.Overrides.MAVLinkUDPPort == 0
	tcpCount := 0
	if needHTTP {
		tcpCount++
	}
	if needTelWS {
		tcpCount++
	}
	if needGraphWS {
		tcpCount++
	}

	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		tryOpts := opts
		if tryOpts.Overrides.BindHost == "" {
			tryOpts.Overrides.BindHost = "127.0.0.1"
		}
		var autoTCP []int
		if tcpCount > 0 {
			ports, err := allocTCP(tcpCount, excluded)
			if err != nil {
				return nil, err
			}
			autoTCP = ports
			idx := 0
			if needHTTP {
				tryOpts.Overrides.HTTPPort = ports[idx]
				idx++
			}
			if needTelWS {
				tryOpts.Overrides.TelemetryWSPort = ports[idx]
				idx++
			}
			if needGraphWS {
				tryOpts.Overrides.GraphWSPort = ports[idx]
			}
		}
		var autoUDP []int
		if needUDP {
			udpPorts, udpErr := allocUDP(1)
			if udpErr != nil {
				return nil, udpErr
			}
			autoUDP = udpPorts
			tryOpts.Overrides.MAVLinkUDPPort = udpPorts[0]
		}
		rt, err := startFn(ctx, tryOpts)
		if err == nil {
			return rt, nil
		}
		lastErr = err
		if !isRetryableAutoAllocatedAddrInUse(err, autoTCP, autoUDP) {
			return nil, err
		}
	}
	return nil, lastErr
}

func ephemeralExcludedTCPPorts(ov PortOverrides) map[int]struct{} {
	excluded := make(map[int]struct{}, 4)
	for _, port := range []int{ov.HTTPPort, ov.TelemetryWSPort, ov.GraphWSPort, ov.MetricsPort} {
		if port > 0 {
			excluded[port] = struct{}{}
		}
	}
	return excluded
}

func isAddrInUseError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, syscall.EADDRINUSE) || strings.Contains(strings.ToLower(err.Error()), "address already in use")
}

// isRetryableAutoAllocatedAddrInUse reports whether err is an EADDRINUSE bind
// failure whose (transport, port) matches one of the ports auto-allocated for
// this StartEphemeral attempt. Explicit caller-pinned port conflicts and
// unrelated bind failures return false.
func isRetryableAutoAllocatedAddrInUse(err error, autoTCP, autoUDP []int) bool {
	if !isAddrInUseError(err) || (len(autoTCP) == 0 && len(autoUDP) == 0) {
		return false
	}
	transport, port, ok := extractBindAddrInUseEndpoint(err)
	if !ok {
		return false
	}
	switch transport {
	case "tcp":
		return slices.Contains(autoTCP, port)
	case "udp":
		return slices.Contains(autoUDP, port)
	default:
		return false
	}
}

func normalizeBindTransport(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "tcp", "tcp4", "tcp6":
		return "tcp"
	case "udp", "udp4", "udp6":
		return "udp"
	default:
		return ""
	}
}

func extractBindAddrInUseEndpoint(err error) (string, int, bool) {
	if err == nil {
		return "", 0, false
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Addr != nil {
		if transport := normalizeBindTransport(opErr.Net); transport != "" {
			switch a := opErr.Addr.(type) {
			case *net.TCPAddr:
				if a.Port > 0 {
					return transport, a.Port, true
				}
			case *net.UDPAddr:
				if a.Port > 0 {
					return transport, a.Port, true
				}
			default:
				if _, portStr, splitErr := net.SplitHostPort(opErr.Addr.String()); splitErr == nil {
					if p, convErr := strconv.Atoi(portStr); convErr == nil && p > 0 {
						return transport, p, true
					}
				}
			}
		}
	}

	msg := err.Error()
	const marker = "listen "
	offset := 0
	for {
		idx := strings.Index(msg[offset:], marker)
		if idx < 0 {
			return "", 0, false
		}
		rest := msg[offset+idx+len(marker):]
		sp := strings.IndexByte(rest, ' ')
		if sp <= 0 {
			offset += idx + len(marker)
			continue
		}
		transport := normalizeBindTransport(rest[:sp])
		if transport == "" {
			offset += idx + len(marker)
			continue
		}
		afterNet := rest[sp+1:]
		colon := strings.Index(afterNet, ": ")
		addrToken := afterNet
		if colon >= 0 {
			addrToken = afterNet[:colon]
		}
		if _, portStr, splitErr := net.SplitHostPort(addrToken); splitErr == nil {
			if p, convErr := strconv.Atoi(portStr); convErr == nil && p > 0 {
				return transport, p, true
			}
		}
		offset += idx + len(marker)
	}
}

// AllocateLoopbackPorts reserves count distinct free TCP ports in 1024..65535
// simultaneously across dual-stack wildcard (":0") and IPv4 loopback
// ("127.0.0.1") before releasing the probe sockets.
func AllocateLoopbackPorts(count int) ([]int, error) {
	return allocateLoopbackPortsExcluding(count, nil)
}

func allocateLoopbackPortsExcluding(count int, excluded map[int]struct{}) ([]int, error) {
	return selectDistinctPorts(count, excluded, probeAvailableTCPPort)
}

func probeAvailableTCPPort() (func(), int, error) {
	return probeAvailableTCPPortWith(
		func() (net.Listener, error) { return net.Listen("tcp", ":0") },
		func(port int) (net.Listener, error) {
			return net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		},
		listenerOwnsLoopbackIPv4,
	)
}

func probeAvailableTCPPortWith(
	listenWildcard func() (net.Listener, error),
	listenLoopback func(int) (net.Listener, error),
	ownsLoopback func(net.Listener, int) bool,
) (func(), int, error) {
	lnWild, err := listenWildcard()
	if err != nil {
		return nil, 0, fmt.Errorf("allocate loopback port: %w", err)
	}
	addr, ok := lnWild.Addr().(*net.TCPAddr)
	if !ok {
		_ = lnWild.Close()
		return nil, 0, fmt.Errorf("allocated port has non-TCP address: %v", lnWild.Addr())
	}
	port := addr.Port
	lnLoop, loopErr := listenLoopback(port)
	if loopErr == nil {
		return func() {
			_ = lnLoop.Close()
			_ = lnWild.Close()
		}, port, nil
	}
	if ownsLoopback(lnWild, port) {
		return func() { _ = lnWild.Close() }, port, nil
	}
	// Port is occupied on 127.0.0.1 by another listener (for example under BSD
	// SO_REUSEADDR or IPV6_V6ONLY=1); keep lnWild open until selectDistinctPorts
	// finishes so the kernel does not re-issue the same port on the next probe.
	return func() { _ = lnWild.Close() }, 0, errProbePortOccupied
}

var errProbePortOccupied = errors.New("host: probed port occupied on 127.0.0.1")

func listenerOwnsLoopbackIPv4(ln net.Listener, port int) bool {
	tcpLn, ok := ln.(*net.TCPListener)
	if !ok {
		return false
	}
	const probeTimeout = 200 * time.Millisecond
	if err := tcpLn.SetDeadline(time.Now().Add(probeTimeout)); err != nil {
		return false
	}
	defer func() { _ = tcpLn.SetDeadline(time.Time{}) }()

	type acceptRes struct {
		remote *net.TCPAddr
		err    error
	}
	accepted := make(chan acceptRes, 1)
	go func() {
		conn, err := tcpLn.Accept()
		if err != nil {
			accepted <- acceptRes{err: err}
			return
		}
		remote, _ := conn.RemoteAddr().(*net.TCPAddr)
		_ = conn.Close()
		accepted <- acceptRes{remote: remote}
	}()

	dialConn, dialErr := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), probeTimeout)
	if dialErr != nil {
		_ = tcpLn.SetDeadline(time.Now())
		<-accepted
		return false
	}
	local, _ := dialConn.LocalAddr().(*net.TCPAddr)
	_ = dialConn.Close()
	res := <-accepted
	return res.err == nil && res.remote != nil && local != nil &&
		res.remote.Port == local.Port && res.remote.IP.Equal(local.IP)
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
		if closeFn != nil {
			closers = append(closers, closeFn)
		}
		if errors.Is(err, errProbePortOccupied) {
			continue
		}
		if err != nil {
			return nil, err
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

// ValidateMAVLinkSigningKeyFile validates an optional local 32-byte owner-only (0600)
// MAVLink v2 signing key file offline without binding sockets or writing KV.
// An exact empty string denotes omission; any non-empty path (including whitespace)
// is validated strictly and fails closed if invalid.
func ValidateMAVLinkSigningKeyFile(path string) (mavcodec.SigningKey, error) {
	return ValidateMAVLinkSigningKeyFileFlag(path, false)
}

// ValidateMAVLinkSigningKeyFileFlag validates a MAVLink v2 signing key file path while
// distinguishing CLI flag omission (explicitlySet=false, path=="") from an explicitly
// supplied empty or whitespace path (which always fails closed).
func ValidateMAVLinkSigningKeyFileFlag(path string, explicitlySet bool) (mavcodec.SigningKey, error) {
	if !explicitlySet && path == "" {
		return mavcodec.SigningKey{}, nil
	}
	return mavlink.LoadSigningKeyFile(path)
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
	_ control.TargetSource             = runtimeMAVLinkBridge{}
	_ control.KeyedTargetSource        = runtimeMAVLinkBridge{}
	_ control.SigningStatusSource      = runtimeMAVLinkBridge{}
	_ control.StationIdentitySource    = runtimeMAVLinkBridge{}
	_ control.ObservationResolver      = runtimeMAVLinkBridge{}
	_ control.KeyedObservationResolver = runtimeMAVLinkBridge{}
	_ control.FrameSender              = runtimeMAVLinkBridge{}
	_ control.SignedFrameSender        = runtimeMAVLinkBridge{}
	_ tak.VehicleSource                = runtimeMAVLinkBridge{}
)

func (b runtimeMAVLinkBridge) GCSSysID() uint8 {
	if b.comp == nil {
		return mavlink.DefaultGCSSysID
	}
	c := b.comp.Load()
	if c == nil {
		return mavlink.DefaultGCSSysID
	}
	return c.GCSSysID()
}

func (b runtimeMAVLinkBridge) ActuationTargetByKey(keyOrEntityID string) (mavlink.ActuationTarget, bool) {
	if b.comp == nil {
		return mavlink.ActuationTarget{}, false
	}
	c := b.comp.Load()
	if c == nil {
		return mavlink.ActuationTarget{}, false
	}
	return c.ActuationTargetByKey(keyOrEntityID)
}

func (b runtimeMAVLinkBridge) ActuationTargetsForSysID(sysid uint8) []mavlink.ActuationTarget {
	if b.comp == nil {
		return nil
	}
	c := b.comp.Load()
	if c == nil {
		return nil
	}
	return c.ActuationTargetsForSysID(sysid)
}

func (b runtimeMAVLinkBridge) ResolveObservationByKey(keyOrEntityID string, obsRev, authorityEpoch uint64, observedMs int64) (uint64, bool) {
	if b.comp == nil {
		return 0, false
	}
	c := b.comp.Load()
	if c == nil {
		return 0, false
	}
	return c.ResolveObservationByKey(keyOrEntityID, obsRev, authorityEpoch, observedMs)
}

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

func (b runtimeMAVLinkBridge) ActuationTargets() []mavlink.ActuationTarget {
	if b.comp == nil {
		return nil
	}
	c := b.comp.Load()
	if c == nil {
		return nil
	}
	return c.ActuationTargets()
}

func (b runtimeMAVLinkBridge) SigningActive() bool {
	if b.comp == nil {
		return false
	}
	c := b.comp.Load()
	if c == nil {
		return false
	}
	return c.SigningActive()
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

func (b runtimeMAVLinkBridge) SendFrameWithTimestamp(frame mavcodec.Frame, peer netip.AddrPort) (uint64, bool, error) {
	if b.comp == nil {
		return 0, false, errors.New("mavlink-ingest component is unavailable")
	}
	c := b.comp.Load()
	if c == nil {
		return 0, false, errors.New("mavlink-ingest component is unavailable")
	}
	return c.SendFrameWithTimestamp(frame, peer)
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
