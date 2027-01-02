package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/admin"
	"github.com/eloxt/fairy/server/internal/adminweb"
	"github.com/eloxt/fairy/server/internal/attachment"
	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/bot"
	"github.com/eloxt/fairy/server/internal/chat"
	"github.com/eloxt/fairy/server/internal/clienttools"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/connector"
	chatctx "github.com/eloxt/fairy/server/internal/context"
	"github.com/eloxt/fairy/server/internal/email"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/modelcatalog"
	"github.com/eloxt/fairy/server/internal/push"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/scheduler"
	"github.com/eloxt/fairy/server/internal/skills"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	syncsvc "github.com/eloxt/fairy/server/internal/sync"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/server/internal/webtools"
	"github.com/eloxt/fairy/server/internal/worker"
	"github.com/eloxt/fairy/shared/protocol"
)

// Options allows injecting custom dependencies (such as FakeProvider/FakeEmbedder in tests).
type Options struct {
	LLMRouter           *llm.Router
	ModelCatalog        *modelcatalog.Service
	AttachmentStorage   attachment.AttachmentStorage
	AttachmentS3Options *attachment.S3StorageOptions
	DiscoveryHTTPClient *http.Client
	ConnectorOAuthHTTP  *http.Client
	ConnectorMCPSafety  *connector.MCPSafetyOverride
	EmailDialerHooks    *email.DialerHooks
	WebSearchHTTPClient *http.Client
	WebFetchHTTPClient  *http.Client
	DecisionClient      llm.DecisionClient
	ClientToolsHubOpts  *clienttools.HubOptions
	PushSender          push.PlatformSender
	APNsHTTPClient      *http.Client
	LegacyEagerTools    bool
	Logger              *slog.Logger
	ShutdownCtx         context.Context
}

// App composes all domain services, HTTP/SSE handlers, and async worker for Fairy Server.
type App struct {
	Config            config.Config
	Store             store.Store
	Bus               realtime.RealtimeBus
	Cache             realtime.StateCache
	Router            *llm.Router
	ModelCatalog      *modelcatalog.Service
	AttachmentStorage attachment.AttachmentStorage
	AttachmentRouter  *attachment.StorageRouter
	AttachmentSvc     *attachment.Service
	ConnectorSvc      *connector.Service
	EmailSvc          *email.Service
	EmailPoller       *email.Poller
	WebToolsSvc       *webtools.Service
	ClientToolsHub    *clienttools.Hub
	AuthSvc           *auth.Service
	AdminSvc          *admin.Service
	BotSvc            *bot.Service
	UsageSvc          *usage.Service
	MemorySvc         *memory.Service
	SkillsSvc         *skills.Service
	SleepConsolidator *memory.SleepConsolidator
	ExtractHealth     *memory.ExtractHealthTracker
	Assembler         *chatctx.Assembler
	ChatSvc           *chat.Service
	SchedulerSvc      *scheduler.Service
	SyncSvc           *syncsvc.Service
	PushDispatcher    *push.Dispatcher
	Worker            *worker.Worker
	logger            *slog.Logger
	mux               *http.ServeMux
	handler           http.Handler
}

func New(cfg config.Config, st store.Store, bus realtime.RealtimeBus, cache realtime.StateCache) (*App, error) {
	return NewWithOptions(cfg, st, bus, cache, Options{})
}

func NewWithOptions(cfg config.Config, st store.Store, bus realtime.RealtimeBus, cache realtime.StateCache, opts Options) (*App, error) {
	if bus == nil {
		bus = realtime.NewMemoryBus()
	}
	if cache == nil {
		cache = realtime.NewMemoryStateCache()
	}

	authSvc := auth.NewService(st, cache, bus, auth.ServiceConfig{
		JWTSecret:            cfg.JWTSecret,
		AccessTokenTTL:       cfg.AccessTokenTTL,
		RefreshTokenTTL:      cfg.RefreshTokenTTL,
		LoginRateLimitMax:    cfg.LoginRateLimitMax,
		LoginRateLimitWindow: cfg.LoginRateLimitWindow,
		TrustProxy:           cfg.TrustProxy,
	})
	usageSvc := usage.NewService(st)
	catalogSvc := opts.ModelCatalog
	if catalogSvc == nil {
		catalogSvc = modelcatalog.New(modelcatalog.Options{
			URL:           cfg.ModelsDevCatalogURL,
			CacheFilePath: cfg.ModelsDevCachePath,
		})
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	adminSvc := admin.NewService(st, authSvc, usageSvc, bus)
	adminSvc.SetSecretKey(cfg.JWTSecret)
	adminSvc.SetStateCache(cache)
	adminSvc.SetModelCatalog(catalogSvc)
	adminSvc.SetAttachmentStorageEnvConfig(cfg.AttachmentStorage)
	if opts.AttachmentS3Options != nil {
		adminSvc.SetAttachmentStorageS3Options(*opts.AttachmentS3Options)
	}
	if opts.DiscoveryHTTPClient != nil {
		adminSvc.SetDiscoveryHTTPClient(opts.DiscoveryHTTPClient)
	}
	sharedDecisionClient := opts.DecisionClient
	if sharedDecisionClient == nil {
		sharedDecisionClient = llm.NewHTTPDecisionClient()
	}
	adminSvc.SetDecisionClient(sharedDecisionClient)
	envSSRFPolicy := ResolveOutboundSSRFEnvPreset(cfg, logger)
	adminSvc.SetOutboundSSRFEnvPreset(envSSRFPolicy)
	initCtx, cancelInit := context.WithTimeout(context.Background(), 5*time.Second)
	effectiveSSRF := adminSvc.SyncGlobalOutboundSSRFPolicy(initCtx)
	effAttStorage, _, effAttErr := adminSvc.LoadEffectiveAttachmentStorageConfig(initCtx)
	if effAttErr != nil {
		logger.Warn("failed to load initial attachment storage config; defaulting to local", "error", effAttErr)
		effAttStorage.Driver = protocol.AttachmentStorageDriverLocal
	}
	cancelInit()
	logger.Info("outbound SSRF policy initialized",
		"mode", effectiveSSRF.Mode,
		"fakeip_cidrs", effectiveSSRF.FakeIPCIDRsRaw,
	)

	var attRouter *attachment.StorageRouter
	if opts.AttachmentStorage != nil {
		if existingRouter, ok := opts.AttachmentStorage.(*attachment.StorageRouter); ok {
			attRouter = existingRouter
		} else {
			attRouter = attachment.NewStorageRouterFromStorage(opts.AttachmentStorage)
		}
		if opts.AttachmentS3Options != nil {
			attRouter.SetS3Options(*opts.AttachmentS3Options)
		}
		adminSvc.SetStorageRouter(attRouter)
	} else {
		var localStore attachment.AttachmentStorage
		if dataDir := strings.TrimSpace(cfg.DataDir); dataDir != "" {
			attDir := filepath.Join(dataDir, "attachments")
			if effAttStorage.Driver == protocol.AttachmentStorageDriverS3 {
				// Lazy initialization avoids os.MkdirAll on startup for read_only: true containers.
				fsStore, err := attachment.NewLazyLocalFSStorage(attDir)
				if err != nil {
					return nil, fmt.Errorf("initialize lazy local attachment storage (%s): %w", dataDir, err)
				}
				localStore = fsStore
			} else {
				fsStore, err := attachment.NewLocalFSStorage(attDir)
				if err != nil {
					return nil, fmt.Errorf("initialize local attachment storage (%s): %w", dataDir, err)
				}
				localStore = fsStore
			}
		} else {
			localStore = attachment.NewMemoryAttachmentStorage()
		}
		attRouter = attachment.NewStorageRouter(localStore, nil, string(effAttStorage.Driver))
		if opts.AttachmentS3Options != nil {
			attRouter.SetS3Options(*opts.AttachmentS3Options)
		}
		adminSvc.SetStorageRouter(attRouter)
		syncCtx, cancelSync := context.WithTimeout(context.Background(), 5*time.Second)
		if syncedEff, syncErr := adminSvc.SyncAttachmentStorageRouter(syncCtx); syncErr != nil {
			logger.Warn("initial attachment storage router sync failed",
				"driver", syncedEff.Driver,
				"error", syncErr,
			)
		} else {
			logger.Info("attachment storage router initialized",
				"driver", syncedEff.Driver,
				"source", syncedEff.Source,
				"bucket", syncedEff.S3.Bucket,
				"config_version", syncedEff.ConfigVersion,
			)
		}
		cancelSync()
	}
	var attStorage attachment.AttachmentStorage = attRouter
	attSvc := attachment.NewServiceWithRouter(st, attRouter)
	attDocCache := attachment.NewParsedDocCache(
		attachment.DefaultDocCacheMaxTotalBytes,
		attachment.DefaultDocCacheMaxEntryBytes,
		attachment.DefaultDocCacheTTL,
	)

	botSvc := bot.NewService(st, bus)
	botSvc.SetOnAfterDeleteBot(func(ctx context.Context) {
		_, _ = attSvc.FlushBlobGC(ctx, time.Now().UTC(), 100)
	})

	if opts.ShutdownCtx != nil && bus != nil {
		startOutboundSSRFSyncListener(opts.ShutdownCtx, bus, adminSvc.SyncGlobalOutboundSSRFPolicy, logger)
		startAttachmentStorageSyncListener(opts.ShutdownCtx, bus, adminSvc.SyncAttachmentStorageRouter, logger)
	}

	router := opts.LLMRouter
	if router == nil {
		router = llm.NewRouter(st, usageSvc, nil)
		router.SetDecisionClient(sharedDecisionClient)
	} else if opts.DecisionClient != nil {
		router.SetDecisionClient(sharedDecisionClient)
	}
	router.SetSecretKey(cfg.JWTSecret)
	router.SetStateCache(cache)

	webToolsOpts := []webtools.ServiceOption{
		webtools.WithFocusExtractor(func(fCtx context.Context, model store.Model, focus, pageText string) (string, error) {
			if model.ID == "" {
				return pageText, nil
			}
			ch, sErr := router.Stream(fCtx, llm.StreamRequest{
				Model:           model,
				SystemPrefix:    "You are a precise webpage content extractor. Extract only the facts, sections, and exact figures/links relevant to the user's focus question. Do not invent information. Write the summary in the same language as the focus query (or the page's primary language if unspecified), preserving proper nouns, code, and URLs verbatim.",
				Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: fmt.Sprintf("Focus: %s\n\nWebpage content:\n%s", focus, pageText)}},
				MaxTokens:       2048,
				DisableThinking: true,
			})
			if sErr != nil {
				return "", sErr
			}
			var sb strings.Builder
			for chunk := range ch {
				if chunk.Err != nil {
					return "", chunk.Err
				}
				sb.WriteString(chunk.Delta)
			}
			return strings.TrimSpace(sb.String()), nil
		}),
	}
	if opts.WebSearchHTTPClient != nil {
		webToolsOpts = append(webToolsOpts, webtools.WithSearchHTTPClient(opts.WebSearchHTTPClient))
	}
	if opts.WebFetchHTTPClient != nil {
		webToolsOpts = append(webToolsOpts, webtools.WithFetchHTTPClient(opts.WebFetchHTTPClient))
	}
	webToolsSvc := webtools.NewService(st, cfg.JWTSecret, webToolsOpts...)
	adminSvc.SetWebToolsService(webToolsSvc)
	adminSvc.SetOnModelUpdated(router.InvalidateCacheCompat)

	memSvc := memory.NewService(st, bus, router)
	sleepConsolidator := memory.NewSleepConsolidator(st, bus, router, usageSvc, opts.Logger)
	memSvc.SetSleepConsolidator(sleepConsolidator)
	assembler := chatctx.NewAssembler(st, memSvc, router)
	assembler.SetAttachmentStorage(attStorage)
	assembler.SetUsageService(usageSvc)
	assembler.SetStateCache(cache)
	adminSvc.SetSystemPromptInvalidator(assembler.AdminSystemPromptProvider())
	if cp, ok := assembler.AdminSystemPromptProvider().(*chatctx.CachedAdminSystemPromptProvider); ok && bus != nil {
		subCtx := opts.ShutdownCtx
		if subCtx == nil {
			subCtx = context.Background()
		}
		if sub, err := cp.StartInvalidationSubscriber(subCtx, bus); err != nil {
			logger.Warn("failed to subscribe admin system prompt invalidation channel", "error", err)
		} else if sub != nil && opts.ShutdownCtx != nil {
			go func() {
				<-opts.ShutdownCtx.Done()
				_ = sub.Close()
			}()
		}
	}
	connectorSvc := connector.NewService(st, bus, cache, connector.ServiceConfig{
		SecretKey:                   cfg.JWTSecret,
		PublicBaseURL:               cfg.PublicBaseURL,
		MobileUniversalLinkCallback: cfg.MobileUniversalLinkCallback,
		OAuthHTTPClient:             opts.ConnectorOAuthHTTP,
		MCPSafetyOverride:           opts.ConnectorMCPSafety,
	})
	var emailHooks email.DialerHooks
	if opts.EmailDialerHooks != nil {
		emailHooks = *opts.EmailDialerHooks
	}
	emailSvc := email.NewService(st, bus, email.ServiceConfig{
		SecretKey:     cfg.JWTSecret,
		DialerHooks:   emailHooks,
		AttachmentSvc: attSvc,
	})
	connectorSvc.SetEmailAccountsProvider(emailSvc.ListAccountDTOs)
	chatSvc := chat.NewService(st, bus, cache, router, memSvc, usageSvc, assembler)
	chatSvc.SetSecretKey(cfg.JWTSecret)
	chatSvc.SetLegacyEagerTools(opts.LegacyEagerTools)

	skillsSvc := skills.NewService(st, bus)
	skillsSvc.SetAttachmentReader(attSvc)
	chatSvc.SetSkillsProvider(skillsSvc)

	var pushSenders []push.PlatformSender
	if opts.PushSender != nil {
		pushSenders = append(pushSenders, opts.PushSender)
	} else {
		apnsSender, apnsEnabled, apnsErr := push.NewAPNsSender(push.APNsConfig{
			KeyID:          cfg.APNsKeyID,
			TeamID:         cfg.APNsTeamID,
			BundleID:       cfg.APNsBundleID,
			PrivateKeyP8:   cfg.APNsPrivateKeyP8,
			PrivateKeyPath: cfg.APNsPrivateKeyPath,
			HTTPClient:     opts.APNsHTTPClient,
		})
		if apnsErr != nil {
			logger.Error("failed to initialize APNs push sender", "error", apnsErr)
			if !cfg.IsDevEnv() {
				return nil, fmt.Errorf("initialize apns sender: %w", apnsErr)
			}
			pushSenders = append(pushSenders, push.NewNoopSender("ios"))
		} else if !apnsEnabled {
			logger.Info("apns push disabled: credentials not configured")
			pushSenders = append(pushSenders, push.NewNoopSender("ios"))
		} else {
			logger.Info("apns push enabled", "bundle_id", cfg.APNsBundleID)
			pushSenders = append(pushSenders, apnsSender)
		}
	}
	pushSenders = append(pushSenders, push.NewFCMSender())
	pushDispatcher := push.NewDispatcher(push.DispatcherOptions{
		Store:   st,
		Cache:   cache,
		Senders: pushSenders,
	})
	if opts.ShutdownCtx != nil {
		go func() {
			<-opts.ShutdownCtx.Done()
			_ = pushDispatcher.Close()
		}()
	}
	chatSvc.SetPushDispatcher(pushDispatcher)
	emailSvc.SetSystemEventPoster(chatSvc)
	emailGate := email.NewRouterSemanticGate(st, router, usageSvc)
	emailFunnel := email.NewFunnelEngine(emailSvc, st, emailGate, chatSvc, pushDispatcher)
	emailPoller := email.NewPoller(emailSvc, st, emailFunnel, email.WithPollerLogger(logger))

	var hubOpts clienttools.HubOptions
	if opts.ClientToolsHubOpts != nil {
		hubOpts = *opts.ClientToolsHubOpts
	}
	if hubOpts.ShutdownCtx == nil {
		hubOpts.ShutdownCtx = opts.ShutdownCtx
	}
	clientToolsHub := clienttools.NewHub(authSvc, bus, cache, hubOpts)
	uiToolProv := clienttools.NewUIToolProvider()
	clientToolProv := clienttools.NewClientToolProvider(clientToolsHub, st)

	schedulerSvc := scheduler.NewService(st, bus, chatSvc)
	schedulerSvc.SetScheduledSendSender(chatSvc)
	schedulerSvc.SetPushDispatcher(pushDispatcher)
	// Register cloud built-in web tools, attachment tools, then schedule tools, then V2.4-B UI & client tools, then external connectors to preserve deterministic prefix order.
	attToolProv := attachment.NewAttachmentToolProvider(
		st,
		func(oCtx context.Context, att *store.Attachment) (io.ReadCloser, error) {
			if att == nil {
				return nil, fmt.Errorf("nil attachment")
			}
			return attSvc.OpenContentForAttachment(oCtx, *att)
		},
		attDocCache,
	)
	chatSvc.RegisterToolProvider(webToolsSvc.NewToolProvider())
	chatSvc.RegisterToolProvider(attToolProv)
	chatSvc.RegisterToolProvider(skillsSvc.NewToolProvider())
	chatSvc.RegisterToolProvider(schedulerSvc.NewToolProvider())
	chatSvc.RegisterToolProvider(emailSvc.NewToolProvider())
	chatSvc.RegisterToolProvider(uiToolProv)
	chatSvc.RegisterToolProvider(clientToolProv)
	chatSvc.RegisterToolProvider(connectorSvc.NewToolProvider())
	chatSvc.SetApprovedToolExecutor(approvedToolRouter{
		email:     emailSvc,
		connector: connectorSvc,
	})
	chatSvc.SetClientToolsHub(clientToolsHub)
	chatSvc.SetClientApprovedToolExecutor(clientToolProv)
	clientToolsHub.SetBrowserSessionEventHandler(chatSvc.HandleDesktopBrowserSessionEvent)
	connectorSvc.SetOnApprovalCanceled(func(ctx context.Context, row store.ToolApproval) {
		chatSvc.FinalizeAwaitingMessageIfNoPending(ctx, row.UserID, row.BotID, row.MessageID)
	})
	emailSvc.SetOnApprovalCanceled(func(ctx context.Context, row store.ToolApproval) {
		chatSvc.FinalizeAwaitingMessageIfNoPending(ctx, row.UserID, row.BotID, row.MessageID)
	})
	schedulerSvc.SetOnApprovalCanceled(func(ctx context.Context, row store.ToolApproval) {
		chatSvc.FinalizeAwaitingMessageIfNoPending(ctx, row.UserID, row.BotID, row.MessageID)
	})
	adminSvc.SetOnUserDisabled(chatSvc.CancelUserRuns)
	syncService := syncsvc.NewService(st, bus)
	extractHealth := memory.NewExtractHealthTracker(st, cache)
	adminSvc.SetExtractHealthTracker(extractHealth)

	bgWorker := worker.New(st, router, memSvc, usageSvc, opts.Logger)
	bgWorker.SetStateCache(cache)
	bgWorker.SetExtractHealthTracker(extractHealth)
	bgWorker.SetSleepConsolidator(sleepConsolidator)
	bgWorker.SetAttachmentGC(func(ctx context.Context, now time.Time) error {
		_, _, err := attSvc.RunGC(ctx, now)
		return err
	})
	bgWorker.SetApprovalExpire(func(ctx context.Context, now time.Time) error {
		_, err := chatSvc.ExpirePendingApprovals(ctx, now)
		if err != nil {
			return err
		}
		_, err = chatSvc.ExpirePendingQuestions(ctx, now)
		if err != nil {
			return err
		}
		_, err = chatSvc.ExpirePendingBrowserHandoffs(ctx, now)
		return err
	})
	bgWorker.SetScheduleReclaim(func(ctx context.Context, now time.Time) error {
		_, _, err := schedulerSvc.ReclaimStaleRunsAndOrphans(ctx, now)
		return err
	})
	bgWorker.SetScheduler(schedulerSvc.Run)
	bgWorker.SetEmailPoller(emailPoller.Run)
	adminSvc.SetOverflowStatsProvider(func(sCtx context.Context) (*protocol.ToolOverflowStatsDTO, error) {
		stStats, sErr := st.GetToolOverflowStats(sCtx)
		if sErr != nil {
			return nil, sErr
		}
		lastAt, deleted, freed := bgWorker.OverflowGCStats()
		return &protocol.ToolOverflowStatsDTO{
			BlobCount:       stStats.BlobCount,
			TotalBytes:      stStats.TotalBytes,
			LastGCAt:        lastAt,
			LastGCDeleted:   deleted,
			LastGCFreedByte: freed,
		}, nil
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteOK(w, http.StatusOK, map[string]any{
			"status": "ok",
			"mode":   cfg.Mode,
		})
	})

	auth.NewHandler(authSvc).RegisterRoutes(mux)
	bot.NewHandler(botSvc, authSvc).RegisterRoutes(mux)
	attachment.NewHandler(attSvc, authSvc).RegisterRoutes(mux)
	connector.NewHandler(connectorSvc, authSvc).RegisterRoutes(mux)
	email.NewHandler(emailSvc, authSvc).RegisterRoutes(mux)
	usage.NewHandler(usageSvc, authSvc).RegisterRoutes(mux)
	admin.NewHandler(adminSvc, authSvc).RegisterRoutes(mux)
	memory.NewHandler(memSvc, authSvc).RegisterRoutes(mux)
	skills.NewHandler(skillsSvc, authSvc).RegisterRoutes(mux)
	scheduler.NewHandler(schedulerSvc, authSvc).RegisterRoutes(mux)
	chatHandler := chat.NewHandler(chatSvc, authSvc)
	chatHandler.SetShutdownContext(opts.ShutdownCtx)
	chatHandler.RegisterRoutes(mux)
	clientToolsHub.RegisterRoutes(mux)
	push.NewHandler(st, authSvc, cfg.APNsBundleID).RegisterRoutes(mux)

	syncHandler := syncsvc.NewHandler(syncService, authSvc)
	syncHandler.SetStateCache(cache)
	syncHandler.SetShutdownContext(opts.ShutdownCtx)
	syncHandler.RegisterRoutes(mux)

	adminWebHandler := adminweb.NewHandler()
	mux.HandleFunc("/admin", adminweb.RedirectToAdminRoot)
	mux.Handle("/admin/{path...}", adminWebHandler)

	handler := httpx.Recover(adminweb.ProtectAdminPrefix(httpx.CORS(cfg.AllowOrigin, httpx.LocaleMiddleware(mux))))

	return &App{
		Config:            cfg,
		Store:             st,
		Bus:               bus,
		Cache:             cache,
		Router:            router,
		ModelCatalog:      catalogSvc,
		AttachmentStorage: attStorage,
		AttachmentRouter:  attRouter,
		AttachmentSvc:     attSvc,
		ConnectorSvc:      connectorSvc,
		EmailSvc:          emailSvc,
		EmailPoller:       emailPoller,
		WebToolsSvc:       webToolsSvc,
		ClientToolsHub:    clientToolsHub,
		AuthSvc:           authSvc,
		AdminSvc:          adminSvc,
		BotSvc:            botSvc,
		UsageSvc:          usageSvc,
		MemorySvc:         memSvc,
		SkillsSvc:         skillsSvc,
		SleepConsolidator: sleepConsolidator,
		ExtractHealth:     extractHealth,
		Assembler:         assembler,
		ChatSvc:           chatSvc,
		SchedulerSvc:      schedulerSvc,
		SyncSvc:           syncService,
		PushDispatcher:    pushDispatcher,
		Worker:            bgWorker,
		logger:            logger,
		mux:               mux,
		handler:           handler,
	}, nil
}

func (a *App) Handler() http.Handler {
	return a.handler
}

func (a *App) Bootstrap(ctx context.Context) error {
	if err := a.AuthSvc.BootstrapOwner(
		ctx,
		a.Config.BootstrapAdminEmail,
		a.Config.BootstrapAdminPassword,
		a.Config.BootstrapAdminNickname,
	); err != nil {
		return err
	}
	a.ConnectorSvc.WarnIfInsecureOAuthCallback(ctx, a.logger, !a.Config.IsDevEnv())
	return nil
}

// RunStartupRecovery executes bounded 30-minute crash/restart convergence before serving traffic.
func (a *App) RunStartupRecovery(ctx context.Context) (StartupRecoveryReport, error) {
	return a.RunStartupRecoveryAt(ctx, time.Now().UTC())
}

// RunStartupRecoveryAt executes bounded startup recovery using an explicit reference clock.
func (a *App) RunStartupRecoveryAt(ctx context.Context, now time.Time) (StartupRecoveryReport, error) {
	return RunStartupRecovery(ctx, a.Store, a.Bus, a.Cache, a.SchedulerSvc, now, a.logger)
}

// ResolveOutboundSSRFEnvPreset builds the startup outbound SSRF preset from environment variables.
// Backward compatibility: if FAIRY_SSRF_MODE is unset and legacy FAIRY_SSRF_ALLOW_FAKEIP_BENCHMARK_NET=true,
// the startup preset maps cleanly to transparent_proxy with default Fake-IP CIDRs.
// Invalid env values log a warning and fall back safely to strict / default CIDRs.
func ResolveOutboundSSRFEnvPreset(cfg config.Config, logger *slog.Logger) ssrfguard.OutboundPolicy {
	if logger == nil {
		logger = slog.Default()
	}
	def := ssrfguard.DefaultOutboundPolicy()
	mode := def.Mode
	if rawMode := strings.ToLower(strings.TrimSpace(cfg.SSRFMode)); rawMode != "" {
		parsed := protocol.OutboundSSRFMode(rawMode)
		if parsed.IsValid() {
			mode = parsed
		} else {
			logger.Warn("invalid FAIRY_SSRF_MODE; falling back to strict", "value", cfg.SSRFMode)
		}
	} else if cfg.SSRFAllowFakeIPBenchmarkNet {
		mode = ssrfguard.ModeTransparentProxy
		logger.Info("legacy FAIRY_SSRF_ALLOW_FAKEIP_BENCHMARK_NET=true mapped to transparent_proxy startup preset")
	}

	cidrsRaw := def.FakeIPCIDRsRaw
	prefixes := def.FakeIPPrefixes
	if rawCIDRs := strings.TrimSpace(cfg.SSRFFakeIPCIDRs); rawCIDRs != "" {
		if parsedPrefixes, canonical, err := ssrfguard.ParseAndValidateFakeIPCIDRs(rawCIDRs); err == nil {
			prefixes = parsedPrefixes
			cidrsRaw = canonical
		} else {
			logger.Warn("invalid FAIRY_SSRF_FAKEIP_CIDRS; falling back to default Fake-IP CIDRs", "error", err)
		}
	}

	return ssrfguard.OutboundPolicy{
		Mode:           mode,
		FakeIPCIDRsRaw: cidrsRaw,
		FakeIPPrefixes: prefixes,
	}
}

type outboundSSRFSyncPayload struct {
	Mode        protocol.OutboundSSRFMode `json:"mode"`
	FakeIPCIDRs string                    `json:"fakeip_cidrs"`
}

type outboundSSRFSyncConfig struct {
	initialBackoff    time.Duration
	maxBackoff        time.Duration
	reconcileInterval time.Duration
}

func defaultOutboundSSRFSyncConfig() outboundSSRFSyncConfig {
	return outboundSSRFSyncConfig{
		initialBackoff:    time.Second,
		maxBackoff:        30 * time.Second,
		reconcileInterval: 60 * time.Second,
	}
}

func startOutboundSSRFSyncListener(ctx context.Context, bus realtime.RealtimeBus, syncPolicy func(context.Context) ssrfguard.OutboundPolicy, logger *slog.Logger) {
	startOutboundSSRFSyncListenerWithConfig(ctx, bus, syncPolicy, logger, defaultOutboundSSRFSyncConfig())
}

func startOutboundSSRFSyncListenerWithConfig(ctx context.Context, bus realtime.RealtimeBus, syncPolicy func(context.Context) ssrfguard.OutboundPolicy, logger *slog.Logger, cfg outboundSSRFSyncConfig) <-chan struct{} {
	done := make(chan struct{})
	if ctx == nil || bus == nil {
		close(done)
		return done
	}
	if logger == nil {
		logger = slog.Default()
	}
	if cfg.initialBackoff <= 0 {
		cfg.initialBackoff = time.Second
	}
	if cfg.maxBackoff < cfg.initialBackoff {
		cfg.maxBackoff = max(30*time.Second, cfg.initialBackoff)
	}
	if cfg.reconcileInterval <= 0 {
		cfg.reconcileInterval = 60 * time.Second
	}

	reconcileNow := func() {
		if syncPolicy == nil || ctx.Err() != nil {
			return
		}
		syncCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		pol := syncPolicy(syncCtx)
		cancel()
		logger.Debug("reconciled outbound SSRF policy from store",
			"mode", pol.Mode,
			"fakeip_cidrs", pol.FakeIPCIDRsRaw,
		)
	}

	// Attempt initial subscription synchronously so healthy startups are immediately subscribed
	// before NewWithOptions returns, while failed initial subscribes seamlessly enter retry backoff.
	var initialSub realtime.Subscription
	if ctx.Err() == nil {
		if sub, err := bus.Subscribe(ctx, realtime.OutboundSSRFUpdatedChannel()); err == nil {
			initialSub = sub
			reconcileNow()
		} else if ctx.Err() == nil {
			logger.Warn("failed to subscribe outbound SSRF sync channel; will retry with backoff",
				"backoff", cfg.initialBackoff,
				"error", err,
			)
		}
	}

	go func() {
		defer close(done)
		reconcileTicker := time.NewTicker(cfg.reconcileInterval)
		defer reconcileTicker.Stop()

		backoff := cfg.initialBackoff
		sub := initialSub

		waitBackoff := func(d time.Duration) bool {
			timer := time.NewTimer(d)
			defer func() {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
			}()
			for {
				select {
				case <-ctx.Done():
					return false
				case <-reconcileTicker.C:
					reconcileNow()
				case <-timer.C:
					return true
				}
			}
		}

		nextBackoff := func(cur time.Duration) time.Duration {
			n := cur * 2
			if n > cfg.maxBackoff || n <= 0 {
				return cfg.maxBackoff
			}
			return n
		}

		for {
			if ctx.Err() != nil {
				if sub != nil {
					_ = sub.Close()
				}
				return
			}
			if sub == nil {
				if !waitBackoff(backoff) {
					return
				}
				s, err := bus.Subscribe(ctx, realtime.OutboundSSRFUpdatedChannel())
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					logger.Warn("failed to resubscribe outbound SSRF sync channel; will retry",
						"backoff", backoff,
						"error", err,
					)
					backoff = nextBackoff(backoff)
					continue
				}
				sub = s
				reconcileNow()
			}

			subscribedAt := time.Now()
			gotMsg := false
			closed := false
			for !closed {
				select {
				case <-ctx.Done():
					_ = sub.Close()
					return
				case <-reconcileTicker.C:
					reconcileNow()
				case raw, ok := <-sub.Messages():
					if !ok {
						_ = sub.Close()
						sub = nil
						closed = true
						if gotMsg || time.Since(subscribedAt) >= cfg.initialBackoff {
							backoff = cfg.initialBackoff
						}
						if ctx.Err() != nil {
							return
						}
						logger.Warn("outbound SSRF sync subscription closed; reconnecting",
							"backoff", backoff,
						)
						break
					}
					gotMsg = true
					backoff = cfg.initialBackoff
					var evt outboundSSRFSyncPayload
					if err := json.Unmarshal(raw, &evt); err != nil {
						logger.Warn("ignored malformed outbound SSRF sync event", "error", err)
						continue
					}
					pol, err := ssrfguard.NewOutboundPolicy(evt.Mode, evt.FakeIPCIDRs)
					if err != nil {
						logger.Warn("ignored invalid outbound SSRF sync event", "error", err)
						continue
					}
					ssrfguard.SetGlobalPolicy(pol)
					logger.Info("hot-reloaded outbound SSRF policy from cluster bus",
						"mode", pol.Mode,
						"fakeip_cidrs", pol.FakeIPCIDRsRaw,
					)
				}
			}
			if !gotMsg && time.Since(subscribedAt) < cfg.initialBackoff {
				backoff = nextBackoff(backoff)
			}
		}
	}()

	return done
}

func startAttachmentStorageSyncListener(
	ctx context.Context,
	bus realtime.RealtimeBus,
	syncStorage func(context.Context) (config.EffectiveAttachmentStorageConfig, error),
	logger *slog.Logger,
) <-chan struct{} {
	done := make(chan struct{})
	if ctx == nil || bus == nil || syncStorage == nil {
		close(done)
		return done
	}
	if logger == nil {
		logger = slog.Default()
	}
	cfg := defaultOutboundSSRFSyncConfig()

	reconcileNow := func(reason string) {
		if ctx.Err() != nil {
			return
		}
		syncCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		eff, err := syncStorage(syncCtx)
		cancel()
		if err != nil {
			logger.Warn("attachment storage router sync failed",
				"reason", reason,
				"error", err,
			)
			return
		}
		if reason == "bus_event" {
			logger.Info("hot-reloaded attachment storage router from cluster bus",
				"driver", eff.Driver,
				"bucket", eff.S3.Bucket,
				"config_version", eff.ConfigVersion,
			)
		} else {
			logger.Debug("reconciled attachment storage router from store",
				"driver", eff.Driver,
				"bucket", eff.S3.Bucket,
				"config_version", eff.ConfigVersion,
			)
		}
	}

	var initialSub realtime.Subscription
	if ctx.Err() == nil {
		if sub, err := bus.Subscribe(ctx, realtime.AttachmentStorageUpdatedChannel); err == nil {
			initialSub = sub
		} else if ctx.Err() == nil {
			logger.Warn("failed to subscribe attachment storage sync channel; will retry with backoff",
				"backoff", cfg.initialBackoff,
				"error", err,
			)
		}
	}

	go func() {
		defer close(done)
		reconcileTicker := time.NewTicker(cfg.reconcileInterval)
		defer reconcileTicker.Stop()

		backoff := cfg.initialBackoff
		sub := initialSub

		waitBackoff := func(d time.Duration) bool {
			timer := time.NewTimer(d)
			defer func() {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
			}()
			for {
				select {
				case <-ctx.Done():
					return false
				case <-reconcileTicker.C:
					reconcileNow("periodic")
				case <-timer.C:
					return true
				}
			}
		}

		nextBackoff := func(cur time.Duration) time.Duration {
			n := cur * 2
			if n > cfg.maxBackoff || n <= 0 {
				return cfg.maxBackoff
			}
			return n
		}

		for {
			if ctx.Err() != nil {
				if sub != nil {
					_ = sub.Close()
				}
				return
			}
			if sub == nil {
				if !waitBackoff(backoff) {
					return
				}
				s, err := bus.Subscribe(ctx, realtime.AttachmentStorageUpdatedChannel)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					logger.Warn("failed to resubscribe attachment storage sync channel; will retry",
						"backoff", backoff,
						"error", err,
					)
					backoff = nextBackoff(backoff)
					continue
				}
				sub = s
				reconcileNow("resubscribe")
			}

			subscribedAt := time.Now()
			gotMsg := false
			closed := false
			for !closed {
				select {
				case <-ctx.Done():
					_ = sub.Close()
					return
				case <-reconcileTicker.C:
					reconcileNow("periodic")
				case raw, ok := <-sub.Messages():
					if !ok {
						_ = sub.Close()
						sub = nil
						closed = true
						if gotMsg || time.Since(subscribedAt) >= cfg.initialBackoff {
							backoff = cfg.initialBackoff
						}
						if ctx.Err() != nil {
							return
						}
						logger.Warn("attachment storage sync subscription closed; reconnecting",
							"backoff", backoff,
						)
						break
					}
					gotMsg = true
					backoff = cfg.initialBackoff
					var evt realtime.AttachmentStorageUpdatedEvent
					if len(raw) > 0 {
						if err := json.Unmarshal(raw, &evt); err != nil {
							logger.Warn("ignored malformed attachment storage sync event", "error", err)
							continue
						}
					}
					reconcileNow("bus_event")
				}
			}
			if !gotMsg && time.Since(subscribedAt) < cfg.initialBackoff {
				backoff = nextBackoff(backoff)
			}
		}
	}()

	return done
}

type approvedToolRouter struct {
	email     chat.ApprovedToolExecutor
	connector chat.ApprovedToolExecutor
}

func (r approvedToolRouter) ExecuteApprovedTool(
	ctx context.Context,
	userID, botID, sourceKey, toolName string,
	rawArgs json.RawMessage,
	operationID string,
) (string, string, bool, error) {
	if strings.HasPrefix(strings.TrimSpace(sourceKey), "email:") && r.email != nil {
		return r.email.ExecuteApprovedTool(ctx, userID, botID, sourceKey, toolName, rawArgs, operationID)
	}
	return r.connector.ExecuteApprovedTool(ctx, userID, botID, sourceKey, toolName, rawArgs, operationID)
}
