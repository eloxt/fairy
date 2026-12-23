package app

import (
	"context"
	"net/http"

	"github.com/eloxt/fairy/server/internal/admin"
	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/bot"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
)

// App composes all domain services and HTTP handlers for Fairy Server.
type App struct {
	Config   config.Config
	Store    store.Store
	Bus      realtime.RealtimeBus
	Cache    realtime.StateCache
	AuthSvc  *auth.Service
	AdminSvc *admin.Service
	BotSvc   *bot.Service
	UsageSvc *usage.Service
	mux      *http.ServeMux
	handler  http.Handler
}

func New(cfg config.Config, st store.Store, bus realtime.RealtimeBus, cache realtime.StateCache) *App {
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
	})
	usageSvc := usage.NewService(st, cfg.DefaultUSDToCNYRate)
	botSvc := bot.NewService(st, bus)
	adminSvc := admin.NewService(st, authSvc, usageSvc, bus, cfg.DefaultUSDToCNYRate)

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

	handler := httpx.Recover(httpx.CORS(cfg.AllowOrigin, mux))

	return &App{
		Config:   cfg,
		Store:    st,
		Bus:      bus,
		Cache:    cache,
		AuthSvc:  authSvc,
		AdminSvc: adminSvc,
		BotSvc:   botSvc,
		UsageSvc: usageSvc,
		mux:      mux,
		handler:  handler,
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
