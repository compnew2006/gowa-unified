package cmd

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	domainMessage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/message"
	domainUser "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/user"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/chatwoot"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/uiasset"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	litehandler "github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	litejobs "github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/jobs"
	liteservice "github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	litestore "github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	liteui "github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ui"
	litews "github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/utils"
	uimcp "github.com/aldinokemal/go-whatsapp-web-multidevice/ui/mcp"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/ui/rest"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/ui/rest/helpers"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/ui/rest/middleware"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/ui/websocket"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/basicauth"
	"github.com/gofiber/fiber/v3/middleware/cors"
	"github.com/gofiber/fiber/v3/middleware/logger"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"go.mau.fi/whatsmeow"
)

// rootCmd represents the base command when called without any subcommands
var restCmd = &cobra.Command{
	Use:   "rest",
	Short: "Send whatsapp API over http",
	Long:  `This application is from clone https://github.com/aldinokemal/go-whatsapp-web-multidevice`,
	Run:   restServer,
}

func init() {
	rootCmd.AddCommand(restCmd)
	rootCmd.PersistentFlags().BoolVar(
		&config.AppAllowUnauthenticated,
		"allow-unauthenticated",
		config.AppAllowUnauthenticated,
		"expose the API without Basic Auth on a non-loopback bind (INSECURE). Use only behind a reverse proxy that authenticates clients",
	)
	rootCmd.PersistentFlags().StringSliceVar(
		&config.AppTrustedOrigins,
		"trusted-origins",
		config.AppTrustedOrigins,
		"extra browser origins allowed to perform state-changing requests, alongside the request host and APP_CORS_ALLOWED_ORIGINS",
	)
	rootCmd.PersistentFlags().BoolVar(
		&config.ChatwootWebhookAllowUnsigned,
		"chatwoot-webhook-allow-unsigned",
		config.ChatwootWebhookAllowUnsigned,
		"accept Chatwoot webhooks when no webhook secret is configured (INSECURE)",
	)
}
func restServer(_ *cobra.Command, _ []string) {
	// registerMcpOAuth depends on these values being loaded after flag parsing.
	loadMcpOAuthEnvConfig()
	loadHTTPHardeningConfig()
	ensureWebhookSigningSecret()
	enforceAuthenticationPolicy()
	fiberConfig := fiber.Config{
		TrustProxy: true,
		BodyLimit:  int(config.WhatsappSettingMaxVideoSize),
	}

	// Configure proxy settings if trusted proxies are specified
	if len(config.AppTrustedProxies) > 0 {
		fiberConfig.TrustProxyConfig = fiber.TrustProxyConfig{Proxies: config.AppTrustedProxies}
		fiberConfig.ProxyHeader = fiber.HeaderXForwardedHost
	}

	app := fiber.New(fiberConfig)

	// CORS must precede the static routes so cross-origin UIs (gowa-ui) can
	// fetch media under /statics and authenticate with the headers below.
	app.Use(newCORSMiddleware())

	registerStoredStatic(app)

	app.Use(middleware.Recovery())
	app.Use(middleware.RequestTimeout(middleware.DefaultRequestTimeout))
	if config.AppDebug {
		app.Use(logger.New())
	}

	// Device manager - needed for chatwoot webhook and health check
	dm := whatsapp.GetDeviceManager()

	// Health check endpoint (public, no auth)
	// Registered at root path (ignoring AppBasePath) to ensure fixed availability
	// for infrastructure health probes (Kubernetes liveness/readiness, Docker healthcheck, etc.)
	app.Get("/health", func(c fiber.Ctx) error {
		if dm != nil && dm.IsHealthy() {
			return c.SendString("OK")
		}
		return c.Status(http.StatusServiceUnavailable).SendString("Service Unavailable")
	})

	// Chatwoot webhook - registered BEFORE basic auth middleware so Chatwoot can
	// reach it. The handler rejects an empty effective secret unless
	// CHATWOOT_WEBHOOK_ALLOW_UNSIGNED is set. It is shared with the
	// authenticated sync routes registered below.
	var chatwootHandler *rest.ChatwootHandler
	if config.ChatwootEnabled {
		// Auto-provision the inbox, install the per-device client registry, then
		// start the retry worker (registry before worker — see initChatwootForwarding).
		initChatwootForwarding(chatStorageRepo)

		if config.ChatwootWebhookAllowUnsigned {
			logrus.Warn("CHATWOOT_WEBHOOK_ALLOW_UNSIGNED is enabled: Chatwoot webhooks are accepted when the effective secret is empty. Leave this off unless the endpoint is only reachable on a trusted network.")
		}
		chatwootHandler = rest.NewChatwootHandler(appUsecase, sendUsecase, messageUsecase, dm, chatStorageRepo)
		webhookPath := "/chatwoot/webhook"
		if config.AppBasePath != "" {
			webhookPath = config.AppBasePath + webhookPath
		}
		// Both webhook routes read the body before checking a secret, so refuse
		// compressed bodies Fiber would expand up to the app BodyLimit.
		app.Use(webhookPath, middleware.RejectCompressedBody())
		// In front of both webhook routes: a Chatwoot-signed request is only
		// remembered as delivered once it has been answered 2xx.
		app.Use(webhookPath, rest.ChatwootWebhookReplayGuard())
		app.Post(webhookPath, chatwootHandler.HandleWebhook)
		// Per-device webhook: each device's Chatwoot inbox is configured to POST
		// here so agent replies route deterministically to the right device.
		app.Post(webhookPath+"/:device_id", chatwootHandler.HandleDeviceWebhook)
	}

	// OAuth discovery/login/token routes and the OAuth-protected MCP route must
	// be registered before the global Basic Auth middleware. When OAuth is off,
	// existing grants are reconciled and MCP is mounted in its historical location below.
	accounts, err := parseBasicAuthAccounts(config.AppBasicAuthCredential)
	if err != nil {
		logrus.Fatal(err)
	}
	oauthServer, mcpOAuthRegistered, err := registerMcpOAuth(app, dm, accounts)
	if err != nil {
		logrus.Fatalln("Failed to initialize MCP OAuth: ", err.Error())
	}
	if oauthServer != nil {
		defer func() {
			if err := oauthServer.Close(); err != nil {
				logrus.Warnf("MCP OAuth storage close: %v", err)
			}
		}()
	}

	if len(accounts) > 0 {
		app.Use(middleware.WebsocketQueryAuth())
		app.Use(newBasicAuthMiddleware(accounts))
	}

	// State-changing browser requests must come from a trusted origin. Routes
	// registered above (health, stored files, Chatwoot webhooks, OAuth) are
	// unchanged. Non-browser clients that send no Origin or Referer are still
	// accepted.
	app.Use(middleware.BrowserOriginGuard())

	// Create base path group or use app directly
	var apiGroup fiber.Router = app
	if config.AppBasePath != "" {
		apiGroup = app.Group(config.AppBasePath)
	}

	registerDeviceScopedRoutes := func(r fiber.Router) {
		rest.InitRestApp(r, appUsecase)
		rest.InitRestCall(r, callUsecase)
		rest.InitRestChat(r, chatUsecase)
		rest.InitRestSend(r, sendUsecase)
		rest.InitRestSchedule(r, scheduleUsecase)
		rest.InitRestUser(r, userUsecase)
		rest.InitRestMessage(r, messageUsecase, sendUsecase)
		rest.InitRestGroup(r, groupUsecase)
		rest.InitRestNewsletter(r, newsletterUsecase)
		websocket.RegisterRoutes(r, appUsecase)
	}

	// Device management routes (no device_id required)
	rest.InitRestDevice(apiGroup, deviceUsecase)

	// App info (version, limits) for standalone UIs; no device required
	rest.InitRestAppInfo(apiGroup)

	// MCP endpoint — same usecase instances as REST, so both surfaces share
	// one whatsmeow session. With OAuth disabled it keeps the existing global
	// Basic Auth behavior; OAuth-enabled MCP was already mounted above.
	if config.McpEnabled && !mcpOAuthRegistered {
		uimcp.Register(apiGroup, dm, uimcp.Deps{
			App:        appUsecase,
			Send:       sendUsecase,
			Schedule:   scheduleUsecase,
			Chat:       chatUsecase,
			User:       userUsecase,
			Message:    messageUsecase,
			Group:      groupUsecase,
			Newsletter: newsletterUsecase,
		})
	}

	// Chatwoot sync + per-device config routes - require authentication (the
	// webhooks are registered earlier without auth). Registered before
	// headerDeviceGroup so they are not intercepted by DeviceMiddleware.
	if config.ChatwootEnabled {
		apiGroup.Post("/chatwoot/sync", chatwootHandler.SyncHistory)
		apiGroup.Get("/chatwoot/sync/status", chatwootHandler.SyncStatus)
		apiGroup.Get("/chatwoot/configs", chatwootHandler.ListChatwootConfigs)
		apiGroup.Get("/devices/:device_id/chatwoot/config", chatwootHandler.GetChatwootConfig)
		apiGroup.Put("/devices/:device_id/chatwoot/config", chatwootHandler.UpsertChatwootConfig)
		apiGroup.Delete("/devices/:device_id/chatwoot/config", chatwootHandler.DeleteChatwootConfig)
	}

	// Lite API (PR2, spec D1/D3/D20): the ONE mount point for the Lite
	// backend under /api. Later PRs extend registerLiteAPI; no further
	// apiGroup mounts for Lite routes belong in restServer. This must
	// stay above the device-scoped group (see
	// TestDeviceGroupIsRegisteredLast). A Lite store failure is NON-FATAL
	// (fix round 1, Finding 1): the error is logged and the server
	// continues without the Lite /api group, so a corrupt gowa-lite.db
	// never removes pre-existing GOWA function (spec D11).
	liteHub, err := registerLiteAPI(apiGroup)
	if err != nil {
		logrus.Warnf("Lite API disabled: failed to initialize Lite store: %v", err)
	} else {
		// L-17: one Lite cleanup for every restServer exit — this
		// defer covers the normal return; the signal branch calls
		// stopLite explicitly after the HTTP drain (before the
		// chat-storage close), and the listen-error branch calls it
		// before Fatalln (os.Exit skips defers). stopLite is
		// once-only, so the defer is then a no-op.
		defer stopLite()
		if liteHub != nil {
			// Live Lite WS at /ws (PR6): ticket auth, tenant-scoped
			// subscriptions. Mounted here — before the device-scoped
			// group — so DeviceMiddleware never intercepts the handshake.
			app.Get("/ws", liteHub.Handler())
		}
	}

	// Dashboards: the vendored Lite UI is served at "/" (spec D1/D5) and
	// gowa-ui — a separate project released as one HTML file, served from
	// the runtime-downloaded copy — moved to "/gowa". Both sit behind
	// basic auth like the rest of the API surface.
	uiCtx, uiCancel := context.WithCancel(context.Background())
	defer uiCancel()
	registerUIRoute(apiGroup, uiCtx)

	// Device-scoped operations (header-based). This must stay the LAST
	// registration on apiGroup: Group("") registers a root "use" route that
	// matches every path, so DeviceMiddleware would also run for anything
	// mounted after it. TestDeviceGroupIsRegisteredLast pins the order.
	headerDeviceGroup := apiGroup.Group("", middleware.DeviceMiddleware(dm))
	registerDeviceScopedRoutes(headerDeviceGroup)

	go websocket.RunHub()

	// Set auto reconnect to whatsapp server after booting
	go helpers.SetAutoConnectAfterBooting(appUsecase)

	// Set auto reconnect checking with a guaranteed client instance
	startAutoReconnectCheckerIfClientAvailable()

	// Set daily presence pulse scheduler when enabled
	startPresencePulseSchedulerIfEnabled()

	// Listen in a goroutine so we can trap SIGINT/SIGTERM and drain the
	// server cleanly. Without this, Fiber's Listen blocks until the OS
	// kills the process, leaking the Chatwoot Postgres importer pool and
	// the chat storage DB connection.
	listenErr := make(chan error, 1)
	go func() {
		listenErr <- app.Listen(config.AppHost+":"+config.AppPort, fiber.ListenConfig{ListenerNetwork: "tcp"})
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-listenErr:
		if err != nil {
			// Lite jobs/ingest started before Listen; Fatalln's
			// os.Exit would skip the deferred stopLite (L-17).
			stopLite()
			logrus.Fatalln("Failed to start: ", err.Error())
		}
	case sig := <-sigCh:
		logrus.Infof("Received %s — shutting down", sig)
		if scheduleStop != nil {
			scheduleStop()
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := app.ShutdownWithContext(shutdownCtx); err != nil {
			logrus.Warnf("HTTP server shutdown: %v", err)
		}
		// Lite stops after the HTTP drain (no in-flight handler
		// touches the store after close) and before the chat
		// storage close (Lite sends read it via the inbox).
		stopLite()
		// Release any Chatwoot direct-Postgres importer pools opened by per-device
		// sync services. Safe when Chatwoot is disabled or none were initialized.
		if err := chatwoot.CloseAllSyncServices(); err != nil {
			logrus.Warnf("Chatwoot sync close: %v", err)
		}
		if chatStorageDB != nil {
			if err := chatStorageDB.Close(); err != nil {
				logrus.Warnf("Chat storage close: %v", err)
			}
		}
	}
}

// liteShutdownOnce makes stopLite run at most once per process: it
// is deferred at registration and also called explicitly on the
// signal and listen-error exits (L-17).
var liteShutdownOnce sync.Once

// stopLite is the single Lite shutdown path (L-17). Order: stop the
// producers first — rating ticker, then ingest (drains accepted
// events; its hooks may arm business-hours timers, so those disarm
// next), then the timer jobs (each Stop waits for a running tick) —
// then the WS hub (the producers above broadcast through it while
// draining), and the store LAST, so its close checkpoints the WAL
// with nothing left writing. Nil-safe: a failed registerLiteAPI
// leaves every global nil. In-flight HTTP handlers are the caller's
// concern (the signal branch drains HTTP first); a handler or media
// download still running past that only gets sql.ErrConnDone-style
// errors from the closed store, never a panic.
func stopLite() {
	liteShutdownOnce.Do(func() {
		if liteCloseRatingStop != nil {
			liteCloseRatingStop()
		}
		if liteEventIngest != nil {
			liteEventIngest.Stop()
		}
		if liteBusinessHoursStop != nil {
			liteBusinessHoursStop()
		}
		if liteDedupStop != nil {
			liteDedupStop()
		}
		if liteDiskQuotaStop != nil {
			liteDiskQuotaStop()
		}
		if liteBackupStop != nil {
			liteBackupStop()
		}
		if liteWSHub != nil {
			liteWSHub.Stop()
		}
		if liteStore != nil {
			if err := liteStore.Close(); err != nil {
				logrus.Warnf("Lite store close: %v", err)
			}
		}
	})
}

// liteStore is the single Gowa-Lite SQLite store (gowa-lite.db), opened
// once at boot by registerLiteAPI. Later PRs reuse it for auth, devices,
// inbox, and jobs instead of opening the database again.
var liteStore *litestore.Store

// liteWSHub is the Lite WebSocket hub (PR6), and liteEventIngest is the
// bounded-async inbound event pipeline (PR6). Both are set by
// registerLiteAPI and stopped on shutdown.
var liteWSHub *litews.Hub
var liteEventIngest *liteservice.EventIngest

// liteBusinessHoursStop disarms the business-hours away-reply timers
// (PR13). Set by registerLiteAPI, called on shutdown before the
// ingest pipeline stops.
var liteBusinessHoursStop func()

// liteDedupStop disarms the media dedup timer (PR14). Set by
// registerLiteAPI, called on shutdown before the ingest pipeline
// stops.
var liteDedupStop func()

// liteDiskQuotaStop disarms the disk-quota reconciliation timer
// (PR23). Set by registerLiteAPI, called on shutdown.
var liteDiskQuotaStop func()

// liteBackupStop disarms the Lite DB backup timer (PR15: 6h
// periodic backup + prune). Set by registerLiteAPI, called on
// shutdown before the ingest pipeline stops.
var liteBackupStop func()

// liteCloseRatingStop disarms the close-rating prompt retry ticker
// (PR15: 60s resume of queued rating prompts). Set by
// registerLiteAPI, called on shutdown before the ingest pipeline
// stops.
var liteCloseRatingStop func()

// registerLiteAPI opens the Lite store (default storages/gowa-lite.db,
// overridable via LITE_DB_PATH; integrity-checked and migrated at boot)
// and mounts the Lite /api group on apiGroup. PR2 mounts the tenancy and
// super-admin routes; PR3 adds the auth routes and guards /api/admin
// with RequireAuth + RequireSuperAdmin (the single seam that closes the
// PR2 interim where /api/admin was unauthenticated). PR4 adds the device
// + gateway-connection routes, also behind RequireAuth. Every later PR
// extends this function with its own Register*Routes call — the mount
// itself never moves. A failure here is non-fatal by design (fix round
// 1, Finding 1): the caller logs it and continues without the Lite /api
// group.
//
// Exact mount (PR3):
//
//	api := apiGroup.Group("/api")
//	RegisterAuthRoutes(api, auth)                        // login/setup/status public, rest behind RequireAuth
//	RegisterTenancyRoutes(api.Group("", auth.RequireAuth), tenants)
//	RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin), tenants, plans)
//
// Exact mount (PR4 — added below):
//
//	authed := api.Group("", auth.RequireAuth)
//	RegisterTenancyRoutes(authed, tenants)
//	RegisterDeviceRoutes(authed, devices)
//	RegisterGatewayRoutes(authed, gateways)
//	RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin), tenants, plans)
//
// Exact mount (PR9 — added below): RegisterUserRoutes(authed, users)
// and RegisterRoleRoutes(authed, roles) join the shared authed group,
// before the admin group (which stays last).
//
// Exact mount (PR10 — added below): RegisterAnalyticsRoutes(authed,
// analytics) joins the shared authed group, before the admin group
// (which stays last).
//
// Exact mount (PR11 — added below): RegisterGroupRoutes(authed,
// groups) joins the shared authed group, before the admin group
// (which stays last).
//
// Exact mount (PR13 — added below): RegisterBusinessHoursRoutes(authed,
// businessHours) joins the shared authed group, before the admin group
// (which stays last). The ingest worker starts after the
// business-hours hook is wired, so the first ingested event already
// reaches the away-reply hook.
//
//	— the admin group LAST: Fiber v3 registers group middleware as a
//	USE route at the group's prefix, and it runs for every route
//	registered AFTER it on the same parent (same reason the
//	device-scoped group must stay last in restServer). Any route
//	mounted after the admin group would silently require super-admin.
//	The same leak applies to the shared authed group (L-28): the
//	public HMAC webhook routes register on api BEFORE authed exists,
//	or RequireAuth runs ahead of the signature check.
//	TestWebhookRoutesRegisteredBeforeAuthedGroup pins both orders.
func registerLiteAPI(apiGroup fiber.Router) (*litews.Hub, error) {
	// PR15: every migration run is preceded by a pre-migration
	// backup (Lite makeBackup in migrate-multi-gateway.ts) — the
	// hook is set before the store opens, so even the first boot's
	// migrations are covered, and a hook failure aborts the open
	// before any migration applies.
	litestore.MigrationBackupHook = litejobs.BackupBeforeMigration
	st, err := litestore.OpenLiteDB(litestore.DefaultLiteDBPath())
	if err != nil {
		return nil, err
	}
	liteStore = st

	// Lite DB backups (PR15, Lite scripts/backup-db.ts +
	// DB_MAINTENANCE_INTERVAL_MS 6h in server.ts): a backup at boot
	// then every 6h, plus retention prune. Non-fatal — a failed
	// backup logs an ALERT and retries next tick, never stops the
	// server.
	liteBackupStop = startLiteBackupJob()
	tenants := liteservice.NewTenantService(st)
	plans := liteservice.NewPlanService(st)
	// Per-tenant disk quota (PR23, spec D22/R-S3; D30 exception): the
	// Lite guard/recorder pair consulted by GOWA's media-download path
	// (pkg/utils ExtractMedia + DownloadReuploadedMedia) before bytes
	// are written and after a file is stored. The decision and the
	// inventory live in Lite; GOWA only calls the hooks.
	utils.RegisterMediaDownloadHooks(tenants.GuardMediaDownload, tenants.RecordMediaDownload)
	auth := liteservice.NewAuthService(st, tenants)
	gateways := liteservice.NewGatewayService(st)
	devices := liteservice.NewDeviceService(st, tenants, deviceUsecase, gateways)
	// Boot guard (spec D6, Lite Task 1.4/S7): ADMIN_PASSCODE is a
	// first-admin bootstrap credential only. Once a super-admin exists
	// it is dead — it can neither bootstrap nor log anyone in — so a
	// production boot with it still set warns loudly instead of
	// silently keeping a live backdoor credential around.
	if os.Getenv("ADMIN_PASSCODE") != "" {
		if n, err := st.CountSuperAdmins(context.Background()); err == nil && n > 0 {
			logrus.Warn("ADMIN_PASSCODE is set but a super-admin already exists: " +
				"the passcode bootstrap is inert — clear ADMIN_PASSCODE")
		}
	}
	api := apiGroup.Group("/api")
	litehandler.RegisterAuthRoutes(api, auth)
	// Inbox (PR5) + send + webhooks + live WS (PR6): the services are
	// built before the shared authed group exists because the public
	// webhook routes must register on the parent BEFORE that group
	// (L-28) — Fiber group middleware at the /api prefix runs for
	// parent routes registered after it, so creating authed first
	// leaked RequireAuth onto the HMAC-only webhook and a valid
	// delivery without a Lite session got 401 before the signature
	// check. Only construction moved up; the tenant routes still
	// register on authed below, and the admin group stays last.
	inbox := liteservice.NewInboxService(st, tenants, devices, gateways, chatStorageRepo,
		liteEmbeddedMediaFetcher, liteEmbeddedAvatarFetcher)
	hub := litews.NewHub(auth.ConsumeWsTicket, liteWsUserResolver(st), liteBridgeStatusProvider(devices))
	// Fix round 1, I1: presence frames are access-checked (tenant-scoped
	// device + chat); a hub without a checker denies everything.
	hub.PresenceChecker = liteservice.NewPresenceChecker(devices, inbox)
	// The worker starts after the business-hours hook is wired below
	// (PR13): the hook must be set before the first event is ingested.
	ingest := liteservice.NewEventIngest(st, tenants, hub)
	liteWSHub = hub
	liteEventIngest = ingest
	sendSvc := liteservice.NewSendService(st, tenants, devices, gateways, inbox,
		sendUsecase, messageUsecase, chatUsecase, hub, liteEmbeddedDeviceContext)
	litehandler.RegisterWebhookRoutes(api, ingest, gateways)

	// One shared authed group for the tenant-scoped routes; the admin
	// group is mounted LAST (see the comment above — its middleware
	// would otherwise leak onto routes registered after it).
	authed := api.Group("", auth.RequireAuth)
	litehandler.RegisterTenancyRoutes(authed, tenants)
	litehandler.RegisterDeviceRoutes(authed, devices)
	litehandler.RegisterGatewayRoutes(authed, gateways)
	litehandler.RegisterInboxRoutes(authed, inbox)
	litehandler.RegisterSendRoutes(authed, sendSvc)

	// Business hours (PR13): settings CRUD + the delayed away reply.
	// The hook is the enforcement point (Lite upstream-relay.ts:591):
	// every 1:1 inbound message persisted by the ingest pipeline is
	// offered to it. Start() re-arms pending rows from before the
	// restart. Mounted on the shared authed group, BEFORE the admin
	// group (which stays last).
	businessHours := liteservice.NewBusinessHoursService(st, devices,
		liteservice.SendServiceAwayReplySender{Send: sendSvc}, hub)
	litehandler.RegisterBusinessHoursRoutes(authed, businessHours)
	ingest.BusinessHoursHook = businessHours.HandleIngestEvent
	liteBusinessHoursStop = businessHours.Start(context.Background())
	ingest.Start()

	// Media dedup (PR14, spec D9): SHA-256 sweep over GOWA's media
	// directory (config.PathMedia, overridable via LITE_DEDUP_DIR;
	// dry-run via LITE_DEDUP_DRY_RUN=true). A wiring failure is
	// NON-FATAL, like the Lite store failure above: dedup must never
	// block startup, and the job itself never throws (a failed sweep
	// logs and retries next round).
	liteDedupStop = startLiteDedupJob(st)

	// Disk-quota reconciliation (PR23, spec D22/R-S2): prunes media
	// inventory rows for files no longer on disk and logs over-quota
	// tenants; never deletes media. Non-fatal like dedup.
	liteDiskQuotaStop = litejobs.NewDiskQuotaJob(st).Start(context.Background())

	// Schedules (PR7): the durable worker is GOWA's ScheduleService,
	// started by cmd/root.go at boot; the lite adapter only maps Lite
	// schedule rows to GOWA scheduled sends (no worker/lease logic
	// duplicated). The startWorker hook is nil here — root.go owns
	// the worker lifetime (scheduleStop). Mounted on the shared authed
	// group, BEFORE the admin group (which stays last).
	liteScheduler := litejobs.NewScheduler(scheduleUsecase, sendUsecase, liteEmbeddedDeviceContext, nil)
	schedules := liteservice.NewScheduleService(st, devices, liteScheduler, hub)
	litehandler.RegisterScheduleRoutes(authed, schedules)

	// Canned responses (PR8): team-global responses, tenant-scoped.
	// Mounted on the shared authed group, BEFORE the admin group
	// (which stays last).
	canned := liteservice.NewCannedService(st)
	litehandler.RegisterCannedRoutes(authed, canned)

	// Users + roles (PR9): tenant user CRUD and role/permission CRUD.
	// Mounted on the shared authed group, BEFORE the admin group
	// (which stays last).
	users := liteservice.NewUserService(st, tenants)
	litehandler.RegisterUserRoutes(authed, users)
	roles := liteservice.NewRoleService(st)
	litehandler.RegisterRoleRoutes(authed, roles)

	// Analytics (PR10): dashboard counters over the lite store,
	// tenant-scoped, behind analytics:read. Mounted on the shared
	// authed group, BEFORE the admin group (which stays last).
	analytics := liteservice.NewAnalyticsService(st)
	litehandler.RegisterAnalyticsRoutes(authed, analytics)

	// Groups (PR11): per-device + unified group operations, delegating
	// to GOWA's group usecase (embedded) or the remote gateway's
	// /group/* endpoints (remote). Mounted on the shared authed group,
	// BEFORE the admin group (which stays last).
	groups := liteservice.NewGroupService(st, devices, groupUsecase, userUsecase, liteEmbeddedDeviceContext)
	litehandler.RegisterGroupRoutes(authed, groups)

	// Lifecycle + notes + chat state + ratings (PR12): notes, close
	// ratings, claim/assign/close/release/reopen, archive/pin/block/
	// clear/delete. Mounted on the shared authed group, BEFORE the
	// admin group (which stays last).
	lifecycle := liteservice.NewLifecycleService(st, devices, chatUsecase, liteEmbeddedDeviceContext, hub)
	litehandler.RegisterLifecycleRoutes(authed, lifecycle)

	// Settings + backups (PR15): GOWA server settings, inbox policy,
	// close-rating and call auto-reject settings (PR12/PR13
	// carry-overs), plus the send-path inbox-policy enforcement and
	// the close-rating prompt send + retry + ingest capture.
	// Mounted on the shared authed group, BEFORE the admin group
	// (which stays last).
	settings := liteservice.NewSettingsService(st, gateways, devices)
	litehandler.RegisterSettingsRoutes(authed, settings)
	// The policy enforcer runs on user sends (after target
	// resolution, before the gateway call); the rating prompt is a
	// system send and bypasses it (SendSystemText).
	sendSvc.SetPolicyEnforcer(lifecycle.EnforceSendPolicy)
	lifecycle.SetRatingPromptSender(func(ctx context.Context, userID int64, tenantID, connectionID, deviceID, chatJID, message string) (string, error) {
		tctx := liteservice.WithTenant(ctx, tenantID, false)
		res, err := sendSvc.SendSystemText(tctx, userID, deviceID, chatJID, connectionID, message, "")
		if err != nil {
			return "", err
		}
		return res.MessageID, nil
	})
	ingest.CloseRatingHook = lifecycle.HandleCloseRatingIngest
	liteCloseRatingStop = lifecycle.StartRatingRetry(context.Background())

	// Event sink (PR6): the Lite ingest observes GOWA's whatsmeow
	// events. Wiring only — the sink enqueues to a bounded channel and
	// never blocks the event loop. The device id is the storage
	// identity (spec D7), never the alias.
	whatsapp.RegisterExtraEventHandler(func(client *whatsmeow.Client, evt any) {
		deviceID := ""
		if client != nil && client.Store != nil && client.Store.ID != nil {
			deviceID = client.Store.ID.ToNonAD().String()
		}
		if deviceID == "" {
			return
		}
		ingest.HandleWhatsmeowEvent(deviceID, evt)
	})

	litehandler.RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin), tenants, plans)
	return hub, nil
}

// startLiteDedupJob starts the media dedup job for the single tenant
// in the store, or returns nil (logging why) when the job must stay
// off. The job is bound to one tenant and one directory, and GOWA's
// media directory is one shared tree with no per-tenant split — so
// the job starts only while the store holds exactly one tenant.
// With zero or two-plus tenants it stays off (and the timer ticks
// re-check, so a second tenant created at runtime pauses the job
// instead of letting it index that tenant's files under the first
// tenant). The directory defaults to GOWA's media directory
// (config.PathMedia, relative to the process working directory, like
// every other GOWA runtime path); LITE_DEDUP_DIR overrides it, and
// LITE_DEDUP_DRY_RUN=true makes the job report would-link/would-free
// without linking anything.
func startLiteDedupJob(st *litestore.Store) func() {
	dir := strings.TrimSpace(os.Getenv("LITE_DEDUP_DIR"))
	if dir == "" {
		dir = config.PathMedia
	}
	dryRun := os.Getenv("LITE_DEDUP_DRY_RUN") == "true"
	tenants, err := st.ListTenants(context.Background())
	if err != nil {
		logrus.Warnf("media dedup disabled: cannot list tenants: %v", err)
		return nil
	}
	if len(tenants) != 1 {
		logrus.Warnf("media dedup disabled: dedup runs only with exactly one tenant (found %d)", len(tenants))
		return nil
	}
	job := litejobs.NewDedupJob(st, tenants[0].ID, dir, litejobs.WithDedupDryRun(dryRun))
	logrus.Infof("media dedup enabled for tenant %s over %s (dry-run=%v)", tenants[0].ID, dir, dryRun)
	return job.Start(context.Background())
}

// startLiteBackupJob starts the Lite DB backup job (PR15, Lite
// scripts/backup-db.ts + runDatabaseMaintenance in server.ts): a
// VACUUM INTO backup at boot then every 6h, with retention prune
// (periodic 7d, pre-migration 30d). The job never throws — a failed
// backup logs an ALERT and retries next tick — so startup never
// blocks on it.
func startLiteBackupJob() func() {
	job := litejobs.NewBackupJob(litestore.DefaultLiteDBPath())
	logrus.Info("lite db backup enabled: 6h periodic + pre-migration")
	return job.Start(context.Background())
}

// liteEmbeddedDeviceContext returns a context carrying the embedded
// GOWA device (whatsapp.ContextWithDevice), given the device's storage
// id. Injected into the Lite send service so that package stays free
// of the whatsapp infrastructure import.
func liteEmbeddedDeviceContext(ctx context.Context, deviceID string) (context.Context, error) {
	inst, _, err := whatsapp.GetDeviceManager().ResolveDevice(deviceID)
	if err != nil {
		return nil, err
	}
	return whatsapp.ContextWithDevice(ctx, inst), nil
}

// liteWsUserResolver resolves a WS ticket's user id to a ws.WsUser
// (the hub checks IsActive on every connect: a revoked session
// closes the socket).
func liteWsUserResolver(st *litestore.Store) litews.UserResolver {
	return func(ctx context.Context, userID int64) (*litews.WsUser, error) {
		u, err := st.GetUserByID(ctx, userID)
		if err != nil {
			return nil, err
		}
		return &litews.WsUser{
			ID: u.ID, Username: u.Username, DisplayName: u.DisplayName,
			TenantID: u.TenantID, IsSuperAdmin: u.Role == "super_admin", IsActive: u.IsActive,
		}, nil
	}
}

// liteBridgeStatusProvider builds the BRIDGE_STATUS payload for one WS
// user from their scoped devices, grouped by connection. The platform
// super-admin owns no tenant's devices and gets an idle frame.
func liteBridgeStatusProvider(devices *liteservice.DeviceService) litews.StatusProvider {
	return func(ctx context.Context, user *litews.WsUser) (litews.BridgeStatus, error) {
		if user == nil || user.IsSuperAdmin || user.TenantID == nil {
			return litews.BridgeStatus{Message: "idle"}, nil
		}
		tctx := liteservice.WithTenant(ctx, *user.TenantID, false)
		scoped, _, err := devices.ListScopedDevices(tctx)
		if err != nil {
			return litews.BridgeStatus{}, err
		}
		rank := map[string]int{"unknown": 0, "unreachable": 1, "connecting": 2, "connected": 3}
		byConn := map[string]*litews.BridgeConnection{}
		var order []string
		for _, dev := range scoped {
			cn, ok := byConn[dev.ConnectionID]
			if !ok {
				cn = &litews.BridgeConnection{
					ConnectionID: dev.ConnectionID, ConnectionName: dev.ConnectionName, Status: "unknown",
				}
				byConn[dev.ConnectionID] = cn
				order = append(order, dev.ConnectionID)
			}
			cn.UpstreamDevices = append(cn.UpstreamDevices, dev.StorageID)
			if s := liteBridgeDeviceStatus(dev.State); rank[s] > rank[cn.Status] {
				cn.Status = s
			}
		}
		conns := make([]litews.BridgeConnection, 0, len(order))
		for _, key := range order {
			conns = append(conns, *byConn[key])
		}
		msg := "idle"
		if len(conns) > 0 {
			msg = "connected"
		}
		return litews.BridgeStatus{Message: msg, Connections: conns}, nil
	}
}

// liteBridgeDeviceStatus maps a GOWA device state onto a Lite bridge
// status (src/lib/bridge-status.ts).
func liteBridgeDeviceStatus(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "connected", "logged_in":
		return "connected"
	case "connecting":
		return "connecting"
	case "disconnected":
		return "unreachable"
	default:
		return "unknown"
	}
}

// liteEmbeddedMediaFetcher downloads one message's media on the
// embedded device via the message usecase (PR5). deviceID is the
// canonical storage id (a JID); the device manager resolves it to the
// live instance. The service validated tenancy before calling this.
func liteEmbeddedMediaFetcher(ctx context.Context, deviceID, chatJID, messageID string) (string, string, int64, error) {
	inst, _, err := whatsapp.GetDeviceManager().ResolveDevice(deviceID)
	if err != nil {
		return "", "", 0, err
	}
	resp, err := messageUsecase.DownloadMedia(whatsapp.ContextWithDevice(ctx, inst),
		domainMessage.DownloadMediaRequest{MessageID: messageID, Phone: chatJID})
	if err != nil {
		return "", "", 0, err
	}
	return resp.MIMEType, resp.FilePath, resp.FileSize, nil
}

// liteEmbeddedAvatarFetcher fetches one JID's avatar on the embedded
// device via the user usecase, then downloads the CDN URL through the
// SSRF-safe public fetch (PR5). An unset avatar is ErrAvatarNotSet.
func liteEmbeddedAvatarFetcher(ctx context.Context, deviceID, jid string) (string, []byte, error) {
	inst, _, err := whatsapp.GetDeviceManager().ResolveDevice(deviceID)
	if err != nil {
		return "", nil, err
	}
	resp, err := userUsecase.Avatar(whatsapp.ContextWithDevice(ctx, inst),
		domainUser.AvatarRequest{Phone: jid})
	if err != nil {
		return "", nil, err
	}
	if resp.URL == "" {
		return "", nil, liteservice.ErrAvatarNotSet
	}
	return liteservice.FetchPublicImage(ctx, resp.URL)
}

func registerUIRoute(apiGroup fiber.Router, ctx context.Context) {
	if !config.AppUIEnabled {
		// UI disabled (spec D11): keep the original behavior — `/`
		// answers the disabled JSON and the Lite UI is not mounted.
		// The gowa-ui disabled JSON stays at `/gowa`.
		disabled := func(c fiber.Ctx) error {
			return c.JSON(utils.ResponseData{
				Status:  200,
				Code:    "SUCCESS",
				Message: fmt.Sprintf("gowa %s — UI disabled", config.AppVersion),
			})
		}
		apiGroup.Get("/", disabled)
		apiGroup.Get("/gowa", disabled)
		return
	}

	// Lite UI at "/" (vendored dist/ — spec D1/D5). Mounted before the
	// device-scoped group; the handler passes /api, /health, /gowa,
	// /statics, /mcp and every GOWA REST prefix through to their owning
	// routes (see liteui.Handler).
	apiGroup.Use(liteui.Handler(config.AppBasePath))

	uiManager := uiasset.New(uiasset.Config{
		Repo:         config.AppUIRepo,
		AssetName:    config.AppUIAssetName,
		CacheDir:     config.PathUICache,
		GithubToken:  config.AppUIGithubToken,
		Interval:     config.AppUIUpdateInterval,
		PinnedSHA256: config.AppUIAssetSHA256,
	})
	if err := uiManager.LoadCache(); err != nil {
		logrus.Infof("[UI_ASSET] no cached dashboard yet: %v", err)
	}
	if config.AppUIAutoUpdate {
		go func() {
			if err := uiManager.EnsureLatest(ctx); err != nil {
				logrus.Warnf("[UI_ASSET] initial dashboard download failed: %v", err)
			}
		}()
		go uiManager.StartAutoUpdate(ctx)
	}

	apiGroup.Get("/gowa", func(c fiber.Ctx) error {
		content, etag, ok := uiManager.Content()
		if !ok {
			c.Type("html")
			return c.Send(uiasset.FallbackHTML(config.AppVersion, config.AppUIRepo))
		}
		quoted := `"` + etag + `"`
		c.Set(fiber.HeaderCacheControl, "no-cache")
		c.Set(fiber.HeaderETag, quoted)
		if c.Get(fiber.HeaderIfNoneMatch) == quoted {
			return c.SendStatus(fiber.StatusNotModified)
		}
		c.Type("html")
		return c.Send(content)
	})
}

func newCORSMiddleware() fiber.Handler {
	origins := []string{"*"}
	if len(config.AppCORSAllowedOrigins) > 0 {
		origins = config.AppCORSAllowedOrigins
	}
	oauthAuthorizePath := ""
	if config.McpOAuthEnabled {
		if issuer, err := url.Parse(strings.TrimSpace(config.McpOAuthIssuerURL)); err == nil {
			oauthAuthorizePath = strings.TrimRight(issuer.Path, "/") + "/oauth/authorize"
		}
	}
	return cors.New(cors.Config{
		AllowOrigins: origins,
		AllowMethods: []string{"GET", "POST", "HEAD", "PUT", "PATCH", "DELETE"},
		AllowHeaders: []string{"Origin", "Content-Type", "Accept", "Authorization", middleware.DeviceIDHeader},
		Next: func(c fiber.Ctx) bool {
			return oauthAuthorizePath != "" && c.Path() == oauthAuthorizePath
		},
	})
}

func newBasicAuthMiddleware(accounts basicAuthAccounts) fiber.Handler {
	return basicauth.New(basicauth.Config{
		Authorizer: func(username, password string, _ fiber.Ctx) bool {
			return accounts.validate(username, password)
		},
	})
}
