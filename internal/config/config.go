package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"

	"github.com/spf13/viper"
	"golang.org/x/crypto/bcrypt"
)

// CheckerEntry defines a named checker with its authentication secret.
type CheckerEntry struct {
	Tag           string `mapstructure:"tag" json:"tag"`
	Secret        string `mapstructure:"secret" json:"secret"`
	DefaultPreset string `mapstructure:"default_preset" json:"default_preset"` // e.g. "common" | "all" | "other"; empty = fall back to Config.DefaultPreset
}

// Config holds all runtime configuration loaded by viper.
type Config struct {
	Server        ServerConfig   `mapstructure:"server"`
	Database      DatabaseConfig `mapstructure:"database"`
	Auth          AuthConfig     `mapstructure:"auth"`
	Checkers      []CheckerEntry `mapstructure:"checkers"`
	DefaultPreset string         `mapstructure:"default_preset"` // global fallback preset; empty = "common"
}

type ServerConfig struct {
	Port int `mapstructure:"port"`
	// LanPort is the host-side port subscription links should carry when
	// it differs from the listen port — compose maps CORE_PORT onto the
	// fixed container port and injects it here (PAILY_SERVER_LAN_PORT).
	// Zero means "same as Port" (direct binary runs).
	LanPort int `mapstructure:"lan_port"`
	// LanBind is the host address compose bound CORE_PORT to
	// (PAILY_SERVER_LAN_BIND, brackets stripped). A specific non-loopback
	// address is the only host direct subscription links can use: the
	// panel may be opened via another hostname/interface where core is
	// not listening (reaudit5 deploy M2).
	LanBind        string   `mapstructure:"lan_bind"`
	LanViaUI       bool     `mapstructure:"lan_via_ui"`
	CORSOrigins    []string `mapstructure:"cors_origins"`
	TrustedProxies []string `mapstructure:"trusted_proxies"` // 默认空：不信任任何代理，ClientIP 使用 RemoteAddr；经反代部署时填写反代网段 CIDR 或具体 IP。
	Verbose        bool     `mapstructure:"verbose"`         // log all requests when true; default false (errors/warnings only)
}

// EffectiveLanPort is the port panel subscription links should carry:
// the injected host-side port when set, else the listen port.
func (c ServerConfig) EffectiveLanPort() int {
	if c.LanPort != 0 {
		return c.LanPort
	}
	return c.Port
}

// normalizeLanBind strips the brackets compose/Docker require around an
// IPv6 host binding (CORE_BIND=[::1]): LanBind carries the bare address,
// and link builders re-bracket IPv6 literals when forming URLs.
func normalizeLanBind(bind string) string {
	bind = strings.TrimSpace(bind)
	if len(bind) >= 2 && bind[0] == '[' && bind[len(bind)-1] == ']' {
		if inner := strings.TrimSpace(bind[1 : len(bind)-1]); net.ParseIP(inner) != nil {
			return inner
		}
	}
	return bind
}

// isLoopbackLanBind reports whether a normalized lan_bind is loopback-only:
// a loopback IP (127.0.0.0/8, ::1) or "localhost" in any case, with or
// without the trailing root dot. Wildcards (0.0.0.0, ::) and specific LAN
// addresses are not loopback.
func isLoopbackLanBind(bind string) bool {
	if ip := net.ParseIP(bind); ip != nil {
		return ip.IsLoopback()
	}
	return strings.EqualFold(strings.TrimSuffix(bind, "."), "localhost")
}

type DatabaseConfig struct {
	Type                   string `mapstructure:"type"` // "sqlite" | "postgres"
	DSN                    string `mapstructure:"dsn"`
	MaxOpenConns           int    `mapstructure:"max_open_conns"`
	MaxIdleConns           int    `mapstructure:"max_idle_conns"`
	ConnMaxLifetimeMinutes int    `mapstructure:"conn_max_lifetime_minutes"`
}

// AuthConfig holds secrets that must be provided via config file or env.
type AuthConfig struct {
	// AdminPassword is the plaintext admin password used during login.
	// Always load from env (PAILY_AUTH_ADMIN_PASSWORD) in production.
	AdminPassword string `mapstructure:"admin_password"`

	// ServiceSecret is the shared Bearer token for fetcher / checker services.
	ServiceSecret string `mapstructure:"service_secret"`

	// JWTSecret is the HMAC key for signing JWTs. Min 32 chars recommended.
	JWTSecret string `mapstructure:"jwt_secret"`

	// SubscribeToken protects the public subscription endpoints (/:format) when
	// set: the response contains working node credentials, so an empty token on
	// a reachable port is an exposure.
	SubscribeToken string `mapstructure:"subscribe_token"`

	// SubscribeRequireToken decides what happens when SubscribeToken is empty.
	// True (default) answers 401: fail-closed in the binary itself, not
	// only in compose's env guard, so a direct run, a hand-written minimal
	// config or a misspelled key cannot silently open the subscription
	// (which carries working node credentials). False keeps the endpoints
	// open and must be written explicitly by an operator who deliberately
	// runs credential-free on a private network; startup still warns.
	SubscribeRequireToken bool `mapstructure:"subscribe_require_token"`
}

// Load reads config from file and environment variables.
// Precedence: env > config file > defaults.
func Load(cfgFile string) (*Config, error) {
	v := viper.New()

	// Environment variables: PAILY_SERVER_PORT, PAILY_DATABASE_DSN, etc.
	v.SetEnvPrefix("PAILY")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()

	// Config file. Without an explicit path, probe only YAML files in a
	// fixed order (R11): viper's name search tries extensions in its own
	// order and finds config.json before config.yaml, so a stray JSON
	// file hijacked the intended YAML config.
	configFile := cfgFile
	if cfgFile != "" {
		v.SetConfigFile(cfgFile)
	} else {
		for _, path := range []string{
			"config.yaml", "config.yml",
			"config/config.yaml", "config/config.yml",
		} {
			if _, err := os.Stat(path); err == nil {
				configFile = path
				v.SetConfigFile(path)
				break
			} else if !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("config: stat %q: %w", path, err)
			}
		}
	}

	// Defaults match the production deployment (PostgreSQL on :21380). Missing
	// config values should not silently fall back to a local SQLite file and a
	// different port than the shipped examples use.
	v.SetDefault("server.port", 21380)
	// Every leaf key needs a default (or an explicit BindEnv) for
	// AutomaticEnv to answer for it during Unmarshal; without one, an
	// env-only setting is silently ignored when the config file lacks
	// the key (audit 9-7). String slices decode comma-separated.
	v.SetDefault("server.cors_origins", []string{})
	v.SetDefault("server.trusted_proxies", []string{})
	v.SetDefault("server.verbose", false)
	v.SetDefault("checkers", []CheckerEntry{})
	v.SetDefault("default_preset", "")
	v.SetDefault("database.type", "postgres")
	v.SetDefault("database.dsn", "")
	v.SetDefault("database.max_open_conns", 0)
	v.SetDefault("database.max_idle_conns", 0)
	v.SetDefault("database.conn_max_lifetime_minutes", 0)
	// Auth defaults keep viper aware of these keys so AutomaticEnv works
	// during Unmarshal.
	v.SetDefault("auth.admin_password", "")
	v.SetDefault("auth.service_secret", "")
	v.SetDefault("auth.jwt_secret", "")
	// subscribe_token needs the same treatment: AutomaticEnv only answers for
	// keys viper already knows, and this one has no config-file presence in the
	// shipped examples, so without a default PAILY_AUTH_SUBSCRIBE_TOKEN was
	// silently ignored and the subscription fell back to unauthenticated.
	v.SetDefault("auth.subscribe_token", "")
	// Same reason: keep the key known so PAILY_AUTH_SUBSCRIBE_REQUIRE_TOKEN
	// works. The default is fail-closed (see AuthConfig): opening the
	// subscription must be an explicit false, never an omission.
	v.SetDefault("auth.subscribe_require_token", true)
	// Keep lan_port known so compose can inject CORE_PORT via
	// PAILY_SERVER_LAN_PORT; zero falls back to server.port.
	v.SetDefault("server.lan_port", 0)
	// Compose exposes the host binding only to the core. When the listener
	// is loopback-only the UI's subscription proxy is the reachable origin;
	// "localhost" is loopback too even though it is not an IP literal.
	// A specific LAN address stays direct, but links must carry that
	// address itself (server.lan_bind), not whatever hostname the panel
	// was opened through.
	// These defaults only register the keys for AutomaticEnv: the env
	// value (e.g. the bracketed IPv6 form "[::1]" compose passes through
	// from CORE_BIND) overrides any default verbatim, so bracket
	// stripping and the loopback derivation happen after Unmarshal,
	// on whichever source actually won.
	v.SetDefault("server.lan_bind", "")
	v.SetDefault("server.lan_via_ui", false)

	if configFile != "" {
		if err := v.ReadInConfig(); err != nil {
			// A file that exists but fails to parse or read must stop
			// startup: silently continuing could point the service at
			// the wrong database. An explicit path that does not exist
			// is fatal the same way; with no probed file at all we skip
			// the read and fall back to defaults + env vars.
			return nil, fmt.Errorf("config: read %q: %w", configFile, err)
		}
	}

	// PAILY_CHECKERS carries a JSON array of checker objects; viper hands
	// env values over as strings, which mapstructure cannot decode into
	// []CheckerEntry on its own.
	if raw, ok := v.Get("checkers").(string); ok {
		entries := []CheckerEntry{}
		if strings.TrimSpace(raw) != "" {
			if err := json.Unmarshal([]byte(raw), &entries); err != nil {
				return nil, fmt.Errorf("config: checkers must be a JSON array: %w", err)
			}
		}
		v.Set("checkers", entries)
	}

	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return nil, err
	}
	cfg.Server.LanBind = normalizeLanBind(cfg.Server.LanBind)
	// Derive the link mode from the normalized bind unless the operator
	// set lan_via_ui explicitly (env or config file); the registered
	// default above is only a placeholder for AutomaticEnv.
	if strings.TrimSpace(os.Getenv("PAILY_SERVER_LAN_VIA_UI")) == "" &&
		!v.InConfig("server.lan_via_ui") {
		cfg.Server.LanViaUI = isLoopbackLanBind(cfg.Server.LanBind)
	}
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	return &cfg, nil
}

// minJWTSecretLen is the shortest JWT secret accepted at startup. HS256 keys
// shorter than this are guessable.
const minJWTSecretLen = 32

// minServiceSecretLen is the shortest service secret accepted at startup.
const minServiceSecretLen = 16

// minCheckerSecretLen is the shortest checker secret accepted at startup.
const minCheckerSecretLen = 16

// minAdminPasswordLen is the shortest plaintext operator credential accepted
// at startup. The panel is operator-facing on a home-LAN deployment (no public
// exposure of the admin port), so 8 characters is the agreed floor — long
// enough to resist spray guessing, short enough to type from memory. The
// machine-consumed secrets below stay at 16.
const minAdminPasswordLen = 8

// minBcryptCost is the lowest bcrypt cost accepted at startup.
const minBcryptCost = 10

// bcryptHashLen is the canonical encoded length: "$2a$10$" plus 22 chars of
// salt and 31 chars of hash in bcrypt's base64 alphabet.
const bcryptHashLen = 60

// minSubscribeTokenLen is the shortest non-empty subscription token accepted at startup.
const minSubscribeTokenLen = 16

// weakSecrets are placeholder values that ship in examples and docs. Accepting
// them in production would leave the deployment wide open.
//
// Keys are written the way normalizePlaceholder rewrites a value, so the
// underscore spelling used by .env.example (CHANGE_ME_admin_password) is
// rejected too: a plain ToLower comparison never matched it, and the shipped
// example therefore started a server whose admin password was public.
var weakSecrets = map[string]bool{
	"":                         true,
	"change-me":                true,
	"changeme":                 true,
	"change-me-admin-password": true,
	"change-me-service-secret": true,
	"change-me-checker-secret": true,
	"password":                 true,
	"secret":                   true,
}

// normalizePlaceholder canonicalises a secret before it is compared against
// weakSecrets: lowercase, and every run of '_' or whitespace folded to a single
// '-'. Without it the blacklist only caught the hyphenated spellings, while the
// placeholders actually shipped in .env.example are underscore-separated.
func normalizePlaceholder(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.Map(func(r rune) rune {
		switch r {
		case '_', ' ', '\t':
			return '-'
		}
		return r
	}, s)
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	return s
}

// isWeakSecret reports whether v is a shipped placeholder in any spelling.
//
// Prefix match on the normalised value, not an exact lookup: placeholders ship
// with suffixes, and one of them ("CHANGE_ME_jwt_secret_at_least_32_chars_long")
// is 42 characters — long enough to satisfy minJWTSecretLen, so an exact-match
// blacklist accepted it and a copied .env.example started a server whose JWT
// key was public. Any suffix, any separator spelling is now rejected.
// IsWeakSecret exposes the startup placeholder check to the panel token
// setter: a token the binary would refuse at boot must not become
// acceptable just because it was typed into the panel (reaudit5 M5).
func IsWeakSecret(v string) bool { return isWeakSecret(v) }

func isWeakSecret(v string) bool {
	n := normalizePlaceholder(v)
	if weakSecrets[n] {
		return true
	}
	return strings.HasPrefix(n, "change-me") || strings.HasPrefix(n, "changeme")
}

// validate refuses an auth configuration that cannot authenticate anyone.
//
// An empty JWT secret lets an attacker sign their own access token, and an
// empty service secret makes an empty Bearer header compare equal to it.
// Compose guards its own entry point with ${VAR:?}, but the binary must not
// depend on that: config files, misspelled env vars and direct runs all reach
// here.
func (c *Config) validate() error {
	if err := c.normalizeTrustedProxies(); err != nil {
		return err
	}
	if c.Server.Port < 1 || c.Server.Port > 65535 {
		return fmt.Errorf("server.port must be between 1 and 65535")
	}
	if c.Server.LanPort < 0 || c.Server.LanPort > 65535 {
		return fmt.Errorf("server.lan_port must be between 0 and 65535 (0 means same as server.port)")
	}
	if strings.TrimSpace(c.Database.DSN) == "" {
		return fmt.Errorf("database.dsn is required: an empty DSN falls back to driver defaults and may connect to the wrong database")
	}
	// 9-F08: the checks below measure the trimmed form while the runtime
	// compares the raw config string (bearerToken trims the presented token).
	// A secret with surrounding whitespace passes validation and then matches
	// nothing; refuse it at startup instead of silently trimming.
	for name, v := range map[string]string{
		"auth.jwt_secret":      c.Auth.JWTSecret,
		"auth.service_secret":  c.Auth.ServiceSecret,
		"auth.admin_password":  c.Auth.AdminPassword,
		"auth.subscribe_token": c.Auth.SubscribeToken,
	} {
		if v != strings.TrimSpace(v) {
			return fmt.Errorf("%s must not have leading or trailing whitespace", name)
		}
	}
	// Checker secrets are bearer-compared after trimming the presented
	// token, so surrounding whitespace here is equally unmatchable (9-8).
	for i, checker := range c.Checkers {
		tag := strings.TrimSpace(checker.Tag)
		if tag == "" {
			return fmt.Errorf("checkers[%d].tag is required: a checker secret without a tag can never authenticate", i)
		}
		if checker.Tag != tag {
			return fmt.Errorf("checkers[%d].tag must not have leading or trailing whitespace", i)
		}
		if checker.Secret != strings.TrimSpace(checker.Secret) {
			return fmt.Errorf("checkers[%d].secret must not have leading or trailing whitespace", i)
		}
		key := strings.TrimSpace(checker.Secret)
		if key == "" {
			return fmt.Errorf("checkers[%d].secret is required", i)
		}
		if isWeakSecret(key) {
			return fmt.Errorf("checkers[%d].secret must not be a placeholder value", i)
		}
		if len(key) < minCheckerSecretLen {
			return fmt.Errorf("checkers[%d].secret must be at least %d characters", i, minCheckerSecretLen)
		}
	}
	jwt := strings.TrimSpace(c.Auth.JWTSecret)
	if jwt == "" {
		return fmt.Errorf("auth.jwt_secret is required: an empty secret allows forged admin tokens")
	}
	if isWeakSecret(jwt) {
		return fmt.Errorf("auth.jwt_secret must not be a placeholder value")
	}
	if len(jwt) < minJWTSecretLen {
		return fmt.Errorf("auth.jwt_secret must be at least %d characters", minJWTSecretLen)
	}
	svc := strings.TrimSpace(c.Auth.ServiceSecret)
	if svc == "" {
		return fmt.Errorf("auth.service_secret is required: an empty secret accepts an empty Bearer token")
	}
	if isWeakSecret(svc) {
		return fmt.Errorf("auth.service_secret must not be a placeholder value")
	}
	if len(svc) < minServiceSecretLen {
		return fmt.Errorf("auth.service_secret must be at least %d characters", minServiceSecretLen)
	}
	admin := strings.TrimSpace(c.Auth.AdminPassword)
	if admin == "" {
		return fmt.Errorf("auth.admin_password is required")
	}
	if isWeakSecret(admin) {
		return fmt.Errorf("auth.admin_password must not be a placeholder value")
	}
	// 9-F09: a bcrypt-prefixed admin password that is not a valid hash makes
	// every login fail at CompareHashAndPassword; fail at startup with a clear
	// message instead of an admin locked out forever.
	// Weak-cost hashes are vulnerable to offline brute force if the config leaks.
	if isBcryptHashString(admin) {
		// bcrypt.Cost only parses the prefix and cost: a hash truncated to
		// 59 chars (or with a non-alphabet salt character) passes Cost yet
		// CompareHashAndPassword can never match it, locking the admin out
		// despite a clean startup. Validate the structure Cost ignores.
		if !isWellFormedBcryptHash(admin) {
			return fmt.Errorf("auth.admin_password is a malformed bcrypt hash: want the canonical %d-character form", bcryptHashLen)
		}
		cost, err := bcrypt.Cost([]byte(admin))
		if err != nil {
			return fmt.Errorf("auth.admin_password is a malformed bcrypt hash: %w", err)
		}
		if cost < minBcryptCost {
			return fmt.Errorf("auth.admin_password bcrypt cost %d is below the minimum %d", cost, minBcryptCost)
		}
	} else if len(admin) < minAdminPasswordLen {
		return fmt.Errorf("auth.admin_password must be at least %d characters", minAdminPasswordLen)
	}
	subscribe := strings.TrimSpace(c.Auth.SubscribeToken)
	if subscribe != "" {
		if isWeakSecret(subscribe) {
			return fmt.Errorf("auth.subscribe_token must not be a placeholder value")
		}
		if len(subscribe) < minSubscribeTokenLen {
			return fmt.Errorf("auth.subscribe_token must be at least %d characters", minSubscribeTokenLen)
		}
	}
	return nil
}

// normalizeTrustedProxies trims each entry (env lists are routinely
// written "a, b" and the space used to fail startup), drops empties, and
// fails closed on any entry that is neither a valid IP nor a valid CIDR,
// so a typo cannot silently widen proxy trust. A /0 entry trusts every
// peer's X-Forwarded-For — legal only as a deliberate choice, so it is
// announced at startup rather than refused (reaudit3 storage low-4).
func (c *Config) normalizeTrustedProxies() error {
	normalized := make([]string, 0, len(c.Server.TrustedProxies))
	for i, proxy := range c.Server.TrustedProxies {
		proxy = strings.TrimSpace(proxy)
		if proxy == "" {
			continue
		}
		if net.ParseIP(proxy) != nil {
			normalized = append(normalized, proxy)
			continue
		}
		_, ipnet, err := net.ParseCIDR(proxy)
		if err != nil {
			return fmt.Errorf("config: server.trusted_proxies[%d] %q: must be a valid IP address or CIDR", i, proxy)
		}
		if ones, _ := ipnet.Mask.Size(); ones == 0 {
			fmt.Fprintf(os.Stderr, "warning: server.trusted_proxies contains %q — every peer is trusted to set X-Forwarded-For, so login throttling keys on a client-supplied address; list only the reverse proxy's own IP/CIDR\n", proxy)
		}
		normalized = append(normalized, proxy)
	}
	c.Server.TrustedProxies = normalized
	return nil
}

// isBcryptHashString reports whether s claims to be a bcrypt hash. Mirrors
// auth.isBcryptHash (the package that consumes the hash).
func isBcryptHashString(s string) bool {
	return strings.HasPrefix(s, "$2a$") || strings.HasPrefix(s, "$2b$") || strings.HasPrefix(s, "$2y$")
}

// isWellFormedBcryptHash reports whether s has the full canonical structure:
// at least bcryptHashLen characters, with the salt+hash body (everything
// after the "$2x$NN$" prefix) drawn from bcrypt's base64 alphabet. Trailing
// characters beyond the canonical length are tolerated because
// CompareHashAndPassword ignores them; a shorter or off-alphabet body can
// never match any password.
func isWellFormedBcryptHash(s string) bool {
	if len(s) < bcryptHashLen {
		return false
	}
	for _, c := range s[7:bcryptHashLen] {
		switch {
		case c == '.' || c == '/':
		case '0' <= c && c <= '9':
		case 'A' <= c && c <= 'Z':
		case 'a' <= c && c <= 'z':
		default:
			return false
		}
	}
	return true
}
