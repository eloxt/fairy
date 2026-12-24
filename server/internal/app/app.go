package app

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/eloxt/fairy/server/internal/admin"
	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/bot"
	"github.com/eloxt/fairy/server/internal/chat"
	"github.com/eloxt/fairy/server/internal/config"
	chatctx "github.com/eloxt/fairy/server/internal/context"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/modelcatalog"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	syncsvc "github.com/eloxt/fairy/server/internal/sync"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/server/internal/worker"
)

// Options allows injecting custom dependencies (such as FakeProvider/FakeEmbedder in tests).
type Options struct {
	LLMRouter           *llm.Router
	ModelCatalog        *modelcatalog.Service
	DiscoveryHTTPClient *http.Client
	Logger              *slog.Logger
	ShutdownCtx         context.Context
}

// App composes all domain services, HTTP/SSE handlers, and async worker for Fairy Server.
type App struct {
	Config       config.Config
	Store        store.Store
	Bus          realtime.RealtimeBus
	Cache        realtime.StateCache
	Router       *llm.Router
	ModelCatalog *modelcatalog.Service
	AuthSvc      *auth.Service
	AdminSvc     *admin.Service
	BotSvc       *bot.Service
	UsageSvc     *usage.Service
	MemorySvc    *memory.Service
	Assembler    *chatctx.Assembler
	ChatSvc      *chat.Service
	SyncSvc      *syncsvc.Service
	Worker       *worker.Worker
	mux          *http.ServeMux
	handler      http.Handler
}

func New(cfg config.Config, st store.Store, bus realtime.RealtimeBus, cache realtime.StateCache) *App {
	return NewWithOptions(cfg, st, bus, cache, Options{})
}

func NewWithOptions(cfg config.Config, st store.Store, bus realtime.RealtimeBus, cache realtime.StateCache, opts Options) *App {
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
	botSvc := bot.NewService(st, bus)
	catalogSvc := opts.ModelCatalog
	if catalogSvc == nil {
		catalogSvc = modelcatalog.New(modelcatalog.Options{
			URL:           cfg.ModelsDevCatalogURL,
			CacheFilePath: cfg.ModelsDevCachePath,
		})
	}
	adminSvc := admin.NewService(st, authSvc, usageSvc, bus)
	adminSvc.SetSecretKey(cfg.JWTSecret)
	adminSvc.SetModelCatalog(catalogSvc)
	if opts.DiscoveryHTTPClient != nil {
		adminSvc.SetDiscoveryHTTPClient(opts.DiscoveryHTTPClient)
	}

	router := opts.LLMRouter
	if router == nil {
		router = llm.NewRouter(st, usageSvc, nil)
	}
	router.SetSecretKey(cfg.JWTSecret)
	memSvc := memory.NewService(st, bus, router)
	assembler := chatctx.NewAssembler(st, memSvc, router)
	chatSvc := chat.NewService(st, bus, cache, router, memSvc, usageSvc, assembler)
	adminSvc.SetOnUserDisabled(chatSvc.CancelUserRuns)
	syncService := syncsvc.NewService(st, bus)
	bgWorker := worker.New(st, router, memSvc, usageSvc, opts.Logger)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteOK(w, http.StatusOK, map[string]any{
			"status": "ok",
			"mode":   cfg.Mode,
		})
	})

	auth.NewHandler(authSvc).RegisterRoutes(mux)
	bot.NewHandler(botSvc, authSvc).RegisterRoutes(mux)
	usage.NewHandler(usageSvc, authSvc).RegisterRoutes(mux)
	admin.NewHandler(adminSvc, authSvc).RegisterRoutes(mux)
	memory.NewHandler(memSvc, authSvc).RegisterRoutes(mux)
	chatHandler := chat.NewHandler(chatSvc, authSvc)
	chatHandler.SetShutdownContext(opts.ShutdownCtx)
	chatHandler.RegisterRoutes(mux)

	syncHandler := syncsvc.NewHandler(syncService, authSvc)
	syncHandler.SetShutdownContext(opts.ShutdownCtx)
	syncHandler.RegisterRoutes(mux)

	handler := httpx.Recover(httpx.CORS(cfg.AllowOrigin, mux))

	return &App{
		Config:       cfg,
		Store:        st,
		Bus:          bus,
		Cache:        cache,
		Router:       router,
		ModelCatalog: catalogSvc,
		AuthSvc:      authSvc,
		AdminSvc:     adminSvc,
		BotSvc:       botSvc,
		UsageSvc:     usageSvc,
		MemorySvc:    memSvc,
		Assembler:    assembler,
		ChatSvc:      chatSvc,
		SyncSvc:      syncService,
		Worker:       bgWorker,
		mux:          mux,
		handler:      handler,
	}
}

func (a *App) Handler() http.Handler {
	return a.handler
}

func (a *App) Bootstrap(ctx context.Context) error {
	return a.AuthSvc.BootstrapOwner(
		ctx,
		a.Config.BootstrapAdminEmail,
		a.Config.BootstrapAdminPassword,
		a.Config.BootstrapAdminNickname,
	)
}
