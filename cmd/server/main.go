package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	// Embed the IANA timezone database so TZ=Asia/Shanghai works on a bare
	// alpine image without a tzdata package; daily traffic buckets rely on it.
	_ "time/tzdata"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/api/handler"
	"github.com/Eiyuuzaki/paily-on-nas/internal/api/middleware"
	"github.com/Eiyuuzaki/paily-on-nas/internal/auth"
	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/internal/checker"
	"github.com/Eiyuuzaki/paily-on-nas/internal/cleanup"
	"github.com/Eiyuuzaki/paily-on-nas/internal/config"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db"

	"github.com/Eiyuuzaki/paily-on-nas/internal/entryip"
	"github.com/Eiyuuzaki/paily-on-nas/internal/fetcher"
	"github.com/Eiyuuzaki/paily-on-nas/internal/migrate"
	"github.com/Eiyuuzaki/paily-on-nas/internal/naming"
	"github.com/Eiyuuzaki/paily-on-nas/internal/node"
	"github.com/Eiyuuzaki/paily-on-nas/internal/safe"
	"github.com/Eiyuuzaki/paily-on-nas/internal/scoring"
	"github.com/Eiyuuzaki/paily-on-nas/internal/source"
	"github.com/Eiyuuzaki/paily-on-nas/internal/sponsor"
	"github.com/Eiyuuzaki/paily-on-nas/internal/templates"
	"github.com/Eiyuuzaki/paily-on-nas/internal/traffic"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format"

	// Trigger format plugin registration via init().
	_ "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format/base64"
	_ "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format/clash"
	_ "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format/singbox"
)

// ipscanInUseQuery skips unreadable names rather than aborting discovery on
// legacy malformed raw JSON (audit2 Astra-06).
func ipscanInUseQuery(dialect string) string {
	if dialect == "sqlite" {
		return `SELECT DISTINCT server FROM nodes
	WHERE archived_at IS NULL AND (CASE WHEN json_valid(raw) THEN json_extract(raw, '$.name') END) LIKE 'CF-%'`
	}
	return `SELECT DISTINCT server FROM nodes
	WHERE archived_at IS NULL AND (paily_safe_jsonb(raw)->>'name') LIKE 'CF-%'`
}

const healthTrendRecentSQL = `
WITH recent AS (
    SELECT id, completed_at
    FROM checker_runs
    WHERE completed_at >= ?
    ORDER BY completed_at DESC, id DESC
    LIMIT 200
)
`

func healthTrendSQL(dialect string) string {
	p50 := `PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY nic.latency_ms)
           FILTER (WHERE nic.latency_ms <> -1)`
	if dialect == "sqlite" {
		p50 = "NULL"
	}
	return healthTrendRecentSQL + `SELECT r.id AS run_id,
       r.completed_at,
       COUNT(nic.id) AS node_count,
       COUNT(nic.id) FILTER (WHERE nic.latency_ms <> -1) AS alive,
       ` + p50 + ` AS p50_latency
FROM recent r
JOIN node_initial_checks nic ON nic.check_run_id = r.id
GROUP BY r.id, r.completed_at
ORDER BY r.completed_at ASC`
}

// Sort by latency within each run so medianCont can interpolate directly.
const healthTrendLatenciesSQL = healthTrendRecentSQL + `SELECT nic.check_run_id, nic.latency_ms
FROM recent r
JOIN node_initial_checks nic ON nic.check_run_id = r.id
WHERE nic.latency_ms <> -1
ORDER BY nic.check_run_id, nic.latency_ms`

type healthTrendRunRow struct {
	RunID       uuid.UUID `gorm:"column:run_id"`
	CompletedAt time.Time `gorm:"column:completed_at"`
	NodeCount   int64     `gorm:"column:node_count"`
	Alive       int64     `gorm:"column:alive"`
	P50Latency  *float64  `gorm:"column:p50_latency"`
}

type healthTrendLatencyRow struct {
	CheckRunID uuid.UUID `gorm:"column:check_run_id"`
	LatencyMs  float64   `gorm:"column:latency_ms"`
}

func fillHealthTrendP50(rows []healthTrendRunRow, latencies []healthTrendLatencyRow) {
	byRun := make(map[uuid.UUID][]float64, len(rows))
	for _, sample := range latencies {
		byRun[sample.CheckRunID] = append(byRun[sample.CheckRunID], sample.LatencyMs)
	}
	for i := range rows {
		if p50 := medianCont(byRun[rows[i].RunID]); !math.IsNaN(p50) {
			rows[i].P50Latency = &p50
		}
	}
}

// queryHealthTrend reads one health-trend snapshot: the run aggregates
// and (on sqlite) the per-run latency samples behind the p50 must come
// from the same snapshot, or a checker round landing between the two
// queries mixes counts from one round set with latencies from another
// (R11). One read-only transaction pins both queries to one snapshot.
func queryHealthTrend(ctx context.Context, db *gorm.DB, cutoff time.Time) ([]healthTrendRunRow, error) {
	dialect := db.Dialector.Name()
	var rows []healthTrendRunRow
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Raw(healthTrendSQL(dialect), cutoff).Scan(&rows).Error; err != nil {
			return err
		}
		if dialect == "sqlite" && len(rows) > 0 {
			var latencies []healthTrendLatencyRow
			if err := tx.Raw(healthTrendLatenciesSQL, cutoff).Scan(&latencies).Error; err != nil {
				return err
			}
			fillHealthTrendP50(rows, latencies)
		}
		return nil
	}, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func medianCont(sorted []float64) float64 {
	if len(sorted) == 0 {
		return math.NaN()
	}
	rank := 0.5 * float64(len(sorted)-1)
	lo, hi := int(math.Floor(rank)), int(math.Ceil(rank))
	return sorted[lo] + (rank-float64(lo))*(sorted[hi]-sorted[lo])
}

// splitList parses a comma-separated environment value, dropping blanks.
func splitList(v string) []string {
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// envIntOr reads an integer environment override, falling back to def.
func envIntOr(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
		log.Warn().Str("key", key).Str("value", v).Int("default", def).
			Msg("environment value is not an integer; using default")
	}
	return def
}

func main() {
	cfgFile := flag.String("config", "", "path to config file (default: ./config.yaml)")
	migrateFlag := flag.Bool("migrate", false, "migrate config tables from SQLite to PostgreSQL, then exit")
	ipscanFlag := flag.Bool("ipscan", false, "probe candidate Cloudflare /24s for fast edge entries, then exit")
	migrateFrom := flag.String("migrate-from", "", "path to source SQLite database file (required with -migrate)")
	flag.Parse()
	log.Logger = log.Output(zerolog.ConsoleWriter{Out: os.Stderr}).Level(zerolog.InfoLevel)

	// ── Migration mode ────────────────────────────────────────────────────────
	if *migrateFlag {
		if *migrateFrom == "" {
			log.Fatal().Msg("-migrate-from is required when using -migrate")
		}
		cfg, err := config.Load(*cfgFile)
		if err != nil {
			log.Fatal().Err(err).Msg("failed to load config")
		}
		if cfg.Database.Type != "postgres" {
			log.Fatal().Msg("target database must be type=postgres in config")
		}
		if err := migrate.Run(*migrateFrom, cfg.Database.DSN); err != nil {
			log.Fatal().Err(err).Msg("migration failed")
		}
		return
	}

	// ── Discovery mode ────────────────────────────────────────────────────────
	// Re-verifies which Cloudflare /24s currently land on a fast edge. Meant to run
	// on a weekly cron; a few hundred low-concurrency probes, nothing more.
	if *ipscanFlag {
		cfg, err := config.Load(*cfgFile)
		if err != nil {
			log.Fatal().Err(err).Msg("failed to load config")
		}
		database, err := db.Init(cfg)
		if err != nil {
			log.Fatal().Err(err).Msg("failed to init database")
		}
		// Two candidate sources, both proven on this line:
		//   · the learned /24 table accumulated by earlier scans (naming)
		//   · the .0/.1 expansion of the 16 CF /16s, taken from the user's own
		//     weekly_optimize.py, which returned 613 HKG landers from 8192 probes on
		//     2026-12-06 — against 46 from 3000 uniformly-sampled addresses.
		cands := naming.ColoCandidates()
		cands = append(cands, entryip.PrefixCandidates()...)
		// Extra candidates from an external scanner (2026-11-23).
		//
		// Measured against XIU2/CloudflareSpeedTest on the same yardstick: its
		// picks landed on 104.21.x and delivered 0.57 MB/s median while our own
		// /24 table landed on 172.66.x at 0.39 MB/s — same colo, same line, +46%
		// from the candidate space alone. Neither tool's latency ranking predicts
		// throughput (Spearman ~0), so what cfst is genuinely better at is
		// sampling; borrowing its addresses while re-measuring them here keeps
		// colo/RTT provenance ours.
		if extra := readCandidateFile(os.Getenv("IPSCAN_EXTRA_FILE")); len(extra) > 0 {
			cands = append(cands, extra...)
			log.Info().Int("extra", len(extra)).Msg("ipscan: external candidates merged")
		}
		// The entry addresses actually in use must always be re-measured: they are
		// what every node dials, and CF routing moves them between colos.
		// v6 entry addresses are included too (2026-11-19): this filter used to
		// be IPv4-only, so no v6 entry ever reached representativeIP and the
		// scan never wrote a colo for one. entry_ips then held 549 v6 rows with
		// an empty colo (the passive path cannot measure colo), and naming fell
		// back to the node-name prefix — the source of labels like CF-US-* on an
		// entry that actually lands on HKG at 41ms. After this change the same
		// scan wrote 227 v6 colos, HKG entries included.
		var inUse []string
		if err := database.Raw(ipscanInUseQuery(database.Dialector.Name())).Scan(&inUse).Error; err != nil {
			// Scanning without the pinned in-use entries would silently
			// drop the addresses that must always be re-probed (9-12).
			log.Fatal().Err(err).Msg("ipscan: failed to query in-use nodes")
		}
		// 2000 rather than 320: the .0/.1 expansion alone is 8192 addresses, and at
		// 320/run a full cover takes 26 weeks. 2000 covers it in ~5 runs.
		limit := envIntOr("IPSCAN_LIMIT", 2000)
		conc := envIntOr("IPSCAN_CONCURRENCY", 16)
		// TargetColos empty means HKG only. Include western edges explicitly, and
		// remember MaxRTTMs then has to rise with them: a HKG lander answers in
		// 50-80 ms while LAX/SJC/SEA answer in 900-1600 ms, so a 250 ms ceiling
		// silently drops every western address.
		scanCtx, stopScan := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		found, probed, err := entryip.Discover(scanCtx, database, entryip.ScanOptions{
			Candidates:      cands,
			Pinned:          inUse,
			Limit:           limit,
			Concurrency:     conc,
			MaxRTTMs:        envIntOr("IPSCAN_MAX_RTT_MS", 250),
			TargetColos:     splitList(os.Getenv("IPSCAN_TARGET_COLOS")),
			StabilityRounds: envIntOr("IPSCAN_STABILITY_ROUNDS", 0),
			VerifyLimit:     envIntOr("IPSCAN_VERIFY_LIMIT", 30),
		})
		stopScan()
		if err != nil {
			log.Fatal().Err(err).Msg("ipscan failed")
		}
		fmt.Printf("ipscan: probed=%d hkg=%d candidates=%d in_use=%d\n", probed, found, len(cands), len(inUse))
		return
	}

	cfg, err := config.Load(*cfgFile)
	if err != nil {
		log.Fatal().Err(err).Msg("failed to load config")
	}

	database, err := db.Init(cfg)
	if err != nil {
		log.Fatal().Err(err).Msg("failed to init database")
	}
	sqlDB, err := database.DB()
	if err != nil {
		log.Fatal().Err(err).Msg("failed to get underlying sql.DB")
	}
	defer sqlDB.Close()

	// Persist consumed refresh-token JTIs so a restart cannot resurrect
	// a rotated refresh token (R11).
	if err := auth.UseRefreshTokenStore(database); err != nil {
		log.Fatal().Err(err).Msg("failed to init refresh token store")
	}

	// Root context: SIGTERM/SIGINT (docker stop / systemctl stop) cancels it,
	// which ends every background loop and lets the shutdown sequence below
	// drain in-flight work. Previously the signal killed the process outright,
	// cutting a checker submission in half and leaving the round's remaining
	// nodes with whatever partial rows had been written.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Detached submissions are tracked so shutdown waits for them instead of
	// exiting underneath a half-written batch.
	tasks := &safe.Group{}

	// ── Dependency wiring ────────────────────────────────────────────────────
	nodeSvc := node.NewService(database)
	upsertSvc := node.NewUpsertService(database)
	sourceSvc := source.NewService(database, nodeSvc)
	scoringSvc := scoring.NewService(database)
	// aliveCache must exist before the fetcher handler: the ingest path asks it
	// to reload so freshly upserted nodes reach subscriptions immediately.
	aliveCache := cache.New(ctx, database, cfg)
	// Publish cache rebuilds after successful background rescore retries.
	scoringSvc.SetRefreshRetrySuccessHook(aliveCache.TriggerRebuild)
	fetchHandler := fetcher.NewHandler(sourceSvc, upsertSvc, aliveCache, tasks, database)
	checkerHandler := checker.NewHandler(database, sourceSvc, nodeSvc, scoringSvc, aliveCache, tasks)
	checkerHandler.StartRecovery(ctx)
	fetchHandler.StartInbox(ctx)

	// Start periodic history cleanup goroutine.
	cleanup.Start(ctx, database, aliveCache, scoringSvc)

	// Start traffic reporter (polls mihomo external-controller for per-source traffic).
	mihomoURL := os.Getenv("MIHOMO_API_URL")
	mihomoSecret := os.Getenv("MIHOMO_API_SECRET")
	if mihomoURL != "" {
		trafficReporter := traffic.New(mihomoURL, mihomoSecret, database)
		safe.GoLoop(ctx, "traffic-reporter", func() { trafficReporter.Run(ctx) })
	}

	sponsorSvc := sponsor.NewService(database)

	// Seed default format configs for every registered format. A format with a
	// built-in template uses the embedded one; otherwise the factory default is
	// used. Customized configs are preserved; never-customized ones are upgraded.
	for _, f := range format.All() {
		defaultCfg := []byte(f.DefaultConfig())
		if embedded, ok := templates.Default(f.Name()); ok {
			defaultCfg = embedded
		}
		db.SeedFormatConfig(database, f.Name(), defaultCfg)
	}

	// Trigger an initial cache rebuild so distribution is ready immediately on startup.
	aliveCache.TriggerRebuild(ctx)

	// Refresh the per-entry-IP view from the deep checks that are already being
	// produced. This costs one query and keeps entry labels/rankings current
	// without any extra probing (2026-11-17).
	safe.GoLoop(ctx, "entryip-passive", func() {
		tick := time.NewTicker(10 * time.Minute)
		defer tick.Stop()
		for {
			if n, err := entryip.RefreshPassive(ctx, database, 6*time.Hour); err != nil {
				log.Warn().Err(err).Msg("entryip: passive refresh failed")
			} else {
				log.Debug().Int("entries", n).Msg("entryip: passive refresh")
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	})

	// Refresh each CF entry's measured colo on its own schedule. Off the request
	// path on purpose: a full sweep over the pool takes minutes, and the earlier
	// inline version inside the checker's PostResults stretched one cycle to 41
	// minutes (2026-11-26). A drift therefore surfaces one cycle late, which is
	// the right trade — the label is a measurement, not a gate.
	safe.GoLoop(ctx, "entryip-colo-probe", func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Minute): // let startup traffic settle first
		}
		tick := time.NewTicker(6 * time.Hour)
		defer tick.Stop()
		for {
			probeCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
			n, err := entryip.ProbeColos(probeCtx, database, entryip.ProbeOptions{})
			cancel()
			if err != nil {
				log.Warn().Err(err).Msg("entryip: colo probe failed")
			} else {
				log.Info().Int("updated", n).Msg("entryip: colo probe")
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	})

	// Repair nodes left unscored by a scoring/config change: a node with history
	// but score 0 is unranked and sinks to the bottom of every subscription.
	safe.Go("scoring-startup-rescore", func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
		if n, err := scoringSvc.RecomputeZeroScores(ctx); err != nil {
			log.Warn().Err(err).Msg("scoring: startup rescore failed")
		} else if scoring.RescoreAllOnStart() {
			log.Info().Int("nodes", n).Msg("scoring: full rescore done (RESCORE_ALL_ON_START) — unset it and restart to return to normal")
		} else {
			log.Info().Int("nodes", n).Msg("scoring: repaired zero scores")
		}
		if n, err := scoringSvc.RecomputeUnmeasuredCappedScores(ctx); err != nil {
			log.Warn().Err(err).Msg("scoring: unmeasured-cap rescore failed")
		} else if n > 0 {
			log.Info().Int("tag_scores", n).Msg("scoring: repaired scores above unmeasured cap")
		}
		aliveCache.TriggerRebuild(ctx)
	})

	// ── HTTP engine ──────────────────────────────────────────────────────────
	gin.SetMode(gin.ReleaseMode)
	engine := gin.New()
	// Handlers pass the gin context to GORM as a context.Context; without
	// the fallback its Done() is nil and request cancellation never
	// reaches the database (audit 6-6).
	engine.ContextWithFallback = true
	// Do not trust forwarded client IP headers by default: login throttling
	// keys on ClientIP, and Gin's default trusts every proxy, letting an
	// attacker rotate a forged X-Forwarded-For past the throttle. Deployments
	// behind a reverse proxy list its network in server.trusted_proxies.
	if err := engine.SetTrustedProxies(cfg.Server.TrustedProxies); err != nil {
		log.Fatal().Err(err).Msg("failed to configure trusted proxies")
	}
	engine.Use(middleware.Logger(cfg.Server.Verbose))
	engine.Use(middleware.Recovery())
	engine.Use(corsMiddleware(cfg.Server.CORSOrigins))
	// Every request body is bounded at the router edge (8 MiB, well above a
	// full check round); auth login/refresh layer a tighter 4 KiB reader.
	engine.Use(middleware.BodyLimit(8 << 20))

	// Service credentials are restricted to the machine-to-machine endpoints.
	// All other API routes require an administrator JWT.
	svcMW := auth.ServiceBearerMiddleware(cfg.Auth.ServiceSecret)
	adminMW := auth.AdminJWTMiddleware(cfg.Auth.JWTSecret, cfg.Auth.AdminPassword)
	sourceCreateMW := auth.AdminOrServiceMiddleware(cfg.Auth.JWTSecret, cfg.Auth.AdminPassword, cfg.Auth.ServiceSecret)
	tokenMgr := handler.NewSubscribeTokenManager(database, cfg.Auth.SubscribeToken)
	subMW := auth.SubscribeTokenMiddleware(tokenMgr.GetContext, cfg.Auth.SubscribeRequireToken)
	if tok, err := tokenMgr.Get(); err != nil {
		log.Error().Err(err).Msg("subscription settings unavailable; refusing subscriptions until recovery")
	} else if tok == "" && cfg.Auth.SubscribeRequireToken {
		// Fail-closed is only discoverable if it is announced: an upgraded
		// non-compose deployment with no token otherwise goes silently
		// from serving subscriptions to 401ing every one of them, with
		// /health still green (reaudit3 storage low-1).
		fmt.Fprintln(os.Stderr, "warning: auth.subscribe_token is empty and auth.subscribe_require_token is on — /clash, /singbox and /base64 refuse every request (401) until a token is set in the panel (or auth.subscribe_require_token is explicitly set to false to serve them unauthenticated)")
	} else if tok == "" && !cfg.Auth.SubscribeRequireToken {
		fmt.Fprintln(os.Stderr, "warning: auth.subscribe_token is empty — /clash, /singbox and /base64 are unauthenticated and expose working node credentials; set it to require a token, and set auth.subscribe_require_token to true to refuse requests while it is unset")
	}

	engine.Use(func(c *gin.Context) {
		p := c.FullPath()
		m := c.Request.Method
		switch {
		case p == "" ||
			p == "/health" ||
			strings.HasPrefix(p, "/api/v1/auth/"):
			// public — no auth required
		case p == "/:format":
			// Subscription output carries node credentials. When a token is
			// configured this endpoint requires it; with no token it stays open
			// (announced once at startup) unless auth.subscribe_require_token is on.
			subMW(c)
		case p == "/api/v1/check/urgent" && m == http.MethodPost:
			// Operator-triggered recheck: the panel holds an admin JWT, scripts
			// hold the service secret. The checker itself never calls this.
			sourceCreateMW(c)
		case strings.HasPrefix(p, "/api/v1/check/"):
			// checker-specific: authenticates via checker secret and injects checker_tag
			middleware.CheckerTagMiddleware(cfg)(c)
		case strings.HasPrefix(p, "/api/v1/fetch/"):
			// service-facing endpoints
			svcMW(c)
		case p == "/api/v1/sources" && m == http.MethodPost:
			// Source creation is shared by the administrator UI and Catcher clients.
			sourceCreateMW(c)
		default:
			adminMW(c)
		}
		if !c.IsAborted() {
			c.Next()
		}
	})

	srv := handler.New(cfg.Auth.AdminPassword, cfg.Auth.JWTSecret, sourceSvc, fetchHandler, nodeSvc, checkerHandler, scoringSvc, sponsorSvc, aliveCache, database, cfg)

	// CF module (opt-in advanced) — registered before RegisterHandlers so the
	// global auth middleware sees these paths and applies adminMW by default.
	cfHandler := handler.NewCFHandler(database)
	cfHandler.SetRebuildTrigger(aliveCache.TriggerRebuild)
	// Recover interrupted token deletions before starting refresh work.
	// Recovery failure must not prevent server startup (audit A-33).
	if err := handler.CleanupTokenStaging(ctx, database); err != nil {
		log.Warn().Err(err).Msg("cf: token staging cleanup failed")
	}
	// Keep each account's quota reading warm. Distribution uses it to drop an
	// account whose Workers quota is spent, and that filter is only as good as
	// the reading behind it; a reading refreshed on demand went stale whenever
	// nobody had the UI open. The pool itself only changes on the checker cycle
	// (every two hours), so a shorter interval is plenty.
	handler.StartUsageRefresher(ctx, database, 5*time.Minute, aliveCache)
	cf := engine.Group("/api/v1/cf")
	{
		cf.GET("/module", cfHandler.Status)
		cf.GET("/summary", cfHandler.Summary)
		cf.POST("/accounts/:id/token", cfHandler.SetToken)
		cf.GET("/accounts/:id/usage", cfHandler.AccountUsage)
		cf.POST("/selfcheck", cfHandler.SelfCheck)
		cf.GET("/accounts/:id/token", cfHandler.TokenStatus)
		cf.POST("/module/activate", cfHandler.Activate)
		cf.POST("/module/deactivate", cfHandler.Deactivate)
		cf.GET("/accounts", cfHandler.ListAccounts)
		cf.POST("/accounts", cfHandler.CreateAccount)
		cf.PUT("/accounts/:id", cfHandler.UpdateAccount)
		cf.DELETE("/accounts/:id", cfHandler.DeleteAccount)
		cf.POST("/accounts/:id/check", cfHandler.CheckAccount)
	}

	// External access: subscription token + public subscription URLs for the
	// panel external-access card (behind adminJWT via the default case).
	eaHandler := handler.NewExtAccessHandler(database, tokenMgr, cfg.Server, cfg.Auth.SubscribeRequireToken)
	ea := engine.Group("/api/v1/extaccess")
	{
		ea.GET("", eaHandler.Root)
		ea.PUT("/token", eaHandler.SetToken)
		ea.POST("/token/rotate", eaHandler.RotateToken)
		ea.PUT("/host", eaHandler.SetHost)
		ea.POST("/test", eaHandler.Test)
	}
	// Operator-facing recheck queue. Registered before RegisterHandlers so the
	// global auth middleware sees these paths (see the switch above).
	engine.POST("/api/v1/check/urgent", checkerHandler.UrgentEnqueue)
	engine.GET("/api/v1/check/pending", checkerHandler.UrgentPending)
	// Config notes: the config page shows why each value is what it is. Separate
	// from GET /api/v1/config, whose flat string map the UI binds into fields.
	engine.GET("/api/v1/config/docs", srv.ConfigDocs)
	// A rejected parameter is answered the way the panel reads failures.
	api.RegisterHandlersWithOptions(engine, srv, api.GinServerOptions{
		ErrorHandler: handler.BindingError,
	})

	// Health probe — no auth required. It pings the database: a process
	// whose DB is gone cannot serve subscriptions, and a constant 200
	// kept compose healthchecks (and dependents waiting on healthy)
	// green through exactly that outage (reaudit3 storage low-8). The
	// ping is bounded so a hung DB cannot hang the probe, and
	// singleflight-cached so unauthenticated probe traffic cannot
	// queue real queries behind health checks (reaudit4 storage M2).
	health := newHealthChecker(sqlDB.PingContext)
	engine.GET("/health", func(c *gin.Context) {
		if err := health.check(c.Request.Context()); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "database unavailable"})
			return
		}
		c.Status(http.StatusOK)
	})

	engine.GET("/api/v1/traffic/stats", trafficStats(database, mihomoURL != ""))

	// Observability endpoints (read-only, same exposure model as traffic/stats).
	// 服务于管理面板「可观测性」卡片：失败原因分布 + 池子健康趋势。
	// fail_reason 空串 = 旧二进制历史数据，归为 unknown；趋势按 check_run
	// 聚合（GROUP BY + JOIN，禁相关子查询——热表教训）。
	parseObsHours := func(c *gin.Context) int {
		h := 48
		if v := c.Query("hours"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 720 {
				h = n
			} else {
				log.Warn().Str("hours", v).Msg("observability hours out of range; using 48")
			}
		}
		return h
	}

	// GET /api/v1/observability/fail-reasons?hours=48
	engine.GET("/api/v1/observability/fail-reasons", func(c *gin.Context) {
		hours := parseObsHours(c)
		type reasonRow struct {
			Reason string `gorm:"column:reason"`
			Count  int64  `gorm:"column:count"`
		}
		var rows []reasonRow
		if err := database.WithContext(c.Request.Context()).
			Table("node_initial_checks").
			Select("COALESCE(NULLIF(fail_reason, ''), 'unknown') AS reason, COUNT(*) AS count").
			Where("latency_ms = -1 AND checked_at >= ?", time.Now().UTC().Add(-time.Duration(hours)*time.Hour)).
			Group("reason").Order("count DESC").
			Scan(&rows).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "query failed"})
			return
		}
		var total int64
		for _, r := range rows {
			total += r.Count
		}
		type reasonItem struct {
			Reason string  `json:"reason"`
			Count  int64   `json:"count"`
			Pct    float64 `json:"pct"`
		}
		items := make([]reasonItem, 0, len(rows))
		for _, r := range rows {
			pct := 0.0
			if total > 0 {
				pct = math.Round(float64(r.Count)/float64(total)*1000) / 10
			}
			items = append(items, reasonItem{Reason: r.Reason, Count: r.Count, Pct: pct})
		}
		c.JSON(http.StatusOK, gin.H{
			"window_hours":   hours,
			"total_failures": total,
			"reasons":        items,
		})
	})

	// /api/v1/observability/paths and /pipeline are registered through the
	// generated OpenAPI handlers (Server.ObservabilityPathQuality /
	// PipelineHealth); path-coverage is not in the spec yet and stays manual.
	pathQualityHandler := handler.NewPathQualityHandler(database)
	// How much of the alive pool carries a data-path verdict, and whether an
	// unverified node is still allowed through. Answers "why is this node still
	// shipping without proof" without a SQL session.
	engine.GET("/api/v1/observability/path-coverage", pathQualityHandler.Coverage)
	// Referential-consistency patrol (count-only orphan checks, verify 8-6).
	engine.GET("/api/v1/observability/consistency", handler.NewConsistencyHandler(database).Get)

	// GET /api/v1/observability/health-trend?hours=48
	engine.GET("/api/v1/observability/health-trend", func(c *gin.Context) {
		hours := parseObsHours(c)
		// 先取窗口内最新的 200 轮，再按时间正序输出。若直接 ORDER BY ASC + LIMIT，
		// 长窗口（如 30 天 ≈360 轮）会截掉最新的轮次、只留下最旧的——与本接口
		// "看最近健康度"的语义相反。total 也用 COUNT(nic.id) 与 alive 同口径，
		// 避免 node_count 与实际写入行数不一致时算出 >100% 的存活率。
		cutoff := time.Now().UTC().Add(-time.Duration(hours) * time.Hour)
		rows, err := queryHealthTrend(c.Request.Context(), database, cutoff)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "query failed"})
			return
		}
		type runItem struct {
			CompletedAt string   `json:"completed_at"`
			Total       int64    `json:"total"`
			Alive       int64    `json:"alive"`
			AlivePct    float64  `json:"alive_pct"`
			P50Latency  *float64 `json:"p50_latency_ms"`
		}
		items := make([]runItem, 0, len(rows))
		for _, r := range rows {
			pct := 0.0
			if r.NodeCount > 0 {
				pct = math.Round(float64(r.Alive)/float64(r.NodeCount)*1000) / 10
			}
			items = append(items, runItem{
				CompletedAt: r.CompletedAt.Format(time.RFC3339),
				Total:       r.NodeCount,
				Alive:       r.Alive,
				AlivePct:    pct,
				P50Latency:  r.P50Latency,
			})
		}
		c.JSON(http.StatusOK, gin.H{
			"window_hours": hours,
			"runs":         items,
		})
	})
	addr := fmt.Sprintf(":%d", cfg.Server.Port)
	log.Info().Str("addr", addr).Msg("paily-core starting")

	// Explicit server: Gin's default http.Server has no timeouts, so a slow or
	// oversized request (login brute force, huge report body) can pin a
	// connection indefinitely.
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           engine,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	serveErr := make(chan error, 1)
	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
			return
		}
		serveErr <- nil
	}()

	select {
	case err := <-serveErr:
		if err != nil {
			log.Fatal().Err(err).Msg("server exited")
		}
		return
	case <-ctx.Done():
	}

	// Graceful stop: refuse new connections, let in-flight requests finish,
	// then wait for detached submissions. Without this the signal killed the
	// process and any checker batch mid-write was lost.
	log.Info().Msg("shutdown: draining in-flight requests")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Warn().Err(err).Msg("shutdown: http server did not drain cleanly")
	}
	cancel()
	if !tasks.Wait(20 * time.Second) {
		log.Warn().Msg("shutdown: background submissions still running, exiting anyway")
	}
	log.Info().Msg("shutdown complete")
}

func corsMiddleware(allowedOrigins []string) gin.HandlerFunc {
	originSet := make(map[string]struct{}, len(allowedOrigins))
	for _, o := range allowedOrigins {
		o = strings.TrimRight(o, "/")
		if o != "" && o != "*" {
			originSet[o] = struct{}{}
		}
	}

	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin == "" {
			c.Next()
			return
		}

		_, allowed := originSet[strings.TrimRight(origin, "/")]

		if allowed {
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Api-Key, X-Request-ID, If-Match")
			// The config page reads ETag plus the Astra-19 key-ownership
			// headers; without exposure a cross-origin UI cannot see them.
			c.Header("Access-Control-Expose-Headers", "ETag, X-Paily-Machine-Keys, X-Paily-Ignored-Keys, X-Paily-Unrecognized-Keys")
			c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		}

		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

// readCandidateFile loads one IP or CIDR per line, ignoring blanks and #comments.
// A missing or unreadable file is not an error: the scan simply runs with its
// built-in candidates, so a broken external seeder never blocks the scan.
func readCandidateFile(path string) []string {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	out := make([]string, 0, 256)
	for _, line := range strings.Split(string(data), "\n") {
		// Strip inline comments too: "1.2.3.4 # note" is not an address.
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		out = append(out, line)
	}
	return out
}
