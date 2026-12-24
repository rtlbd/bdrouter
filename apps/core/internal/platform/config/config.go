// Package config reads the settings of a process from environment variables.
//
// Errors name the variable and the rule it breaks. They never contain the value,
// because a misplaced value may be a credential.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	defaultMaxRequestBodyBytes = 10 << 20
	minPepperBytes             = 16

	// devPrefix marks a secret that is only valid on a developer machine.
	devPrefix = "dev-only-"

	// A process accepts such a secret only when this variable says "development". Without the
	// variable, or with any other value, it refuses to start (docs/SECURITY.md section 10.4).
	environment = "BDROUTER_ENVIRONMENT"
	development = "development"
)

// Serve holds the settings of "bdrouter serve".
type Serve struct {
	LogLevel            slog.Level
	DatabaseURL         Secret // role bdrouter_app
	InferenceAddr       string
	ManagementAddr      string
	AdminAddr           string
	InternalAddr        string
	MaxRequestBodyBytes int64
	APIKeyPepper        Secret
	Gateway             Gateway
}

// Gateway holds what Core needs to reach the AI gateway.
type Gateway struct {
	BaseURL           *url.URL
	ManagedDefaultKey Secret // credential of the gateway profile "managed-default"
	CanaryProvider    string // a provider of that profile, by its name in the gateway
}

// Edge holds the settings of "bdrouter edge", the public part of "bdrouter serve".
type Edge struct {
	LogLevel            slog.Level
	DatabaseURL         Secret // role bdrouter_app
	InferenceAddr       string
	InternalAddr        string
	MaxRequestBodyBytes int64
	APIKeyPepper        Secret
	Gateway             Gateway
}

// Worker holds the settings of "bdrouter worker".
type Worker struct {
	LogLevel     slog.Level
	DatabaseURL  Secret // role bdrouter_app
	InternalAddr string
	Evidence     GatewayEvidence
	Intervals    Intervals
}

// GatewayEvidence holds what the worker needs to read the records of the AI gateway. The
// credential gives full control of the gateway, so no process that serves customers gets it.
type GatewayEvidence struct {
	BaseURL  *url.URL
	Username Secret
	Password Secret
}

// Intervals are the pauses between two rounds of the background jobs.
type Intervals struct {
	Settlement     time.Duration // parked requests, lapsed leases and late evidence
	Sweeper        time.Duration // holds past their expiry
	Outbox         time.Duration
	Reconciliation time.Duration // the incremental runs; full runs are daily
}

// Migrate holds the settings of "bdrouter migrate".
type Migrate struct {
	LogLevel    slog.Level
	DatabaseURL Secret // role bdrouter_owner
}

// LoadServe reads the settings of "bdrouter serve" and reports every problem at once.
func LoadServe(getenv func(string) string) (Serve, error) {
	r := reader{getenv: getenv}
	c := Serve{
		LogLevel:            r.logLevel(),
		DatabaseURL:         r.databaseURL("DATABASE_URL"),
		InferenceAddr:       r.listenAddr("INFERENCE_LISTEN_ADDR", "127.0.0.1:8080"),
		ManagementAddr:      r.listenAddr("MANAGEMENT_LISTEN_ADDR", "127.0.0.1:8081"),
		AdminAddr:           r.listenAddr("ADMIN_LISTEN_ADDR", "127.0.0.1:8082"),
		InternalAddr:        r.internalAddr(),
		MaxRequestBodyBytes: r.positiveInt("MAX_REQUEST_BODY_BYTES", defaultMaxRequestBodyBytes),
		APIKeyPepper:        r.pepper("API_KEY_PEPPER"),
		Gateway: Gateway{
			BaseURL:           r.origin("GATEWAY_BASE_URL"),
			ManagedDefaultKey: r.secret("GATEWAY_PROFILE_KEY_MANAGED_DEFAULT"),
			CanaryProvider:    r.name("GATEWAY_CANARY_PROVIDER"),
		},
	}
	r.noOwnerCredential()
	return c, r.err()
}

// LoadEdge reads the settings of "bdrouter edge".
func LoadEdge(getenv func(string) string) (Edge, error) {
	s, err := LoadServe(getenv)
	r := reader{getenv: getenv, errs: []error{err}}
	for _, name := range []string{adminUsername, adminPassword} {
		if getenv(name) != "" {
			r.fail(name, "must not be given to a process that serves customers; only \"bdrouter worker\" uses it")
		}
	}
	return Edge{
		LogLevel: s.LogLevel, DatabaseURL: s.DatabaseURL, InferenceAddr: s.InferenceAddr, InternalAddr: s.InternalAddr,
		MaxRequestBodyBytes: s.MaxRequestBodyBytes, APIKeyPepper: s.APIKeyPepper, Gateway: s.Gateway,
	}, r.err()
}

// The variables of the gateway's administrative credential.
const (
	adminUsername = "GATEWAY_ADMIN_USERNAME"
	adminPassword = "GATEWAY_ADMIN_PASSWORD"
)

// LoadWorker reads the settings of "bdrouter worker".
func LoadWorker(getenv func(string) string) (Worker, error) {
	r := reader{getenv: getenv}
	c := Worker{
		LogLevel:     r.logLevel(),
		DatabaseURL:  r.databaseURL("DATABASE_URL"),
		InternalAddr: r.internalAddr(),
		Evidence: GatewayEvidence{
			BaseURL: r.origin("GATEWAY_BASE_URL"), Username: r.secret(adminUsername), Password: r.secret(adminPassword),
		},
		Intervals: Intervals{
			Settlement:     r.interval("SETTLEMENT_INTERVAL", 5*time.Second),
			Sweeper:        r.interval("SWEEPER_INTERVAL", 30*time.Second),
			Outbox:         r.interval("OUTBOX_INTERVAL", 5*time.Second),
			Reconciliation: r.interval("RECONCILIATION_INTERVAL", 5*time.Minute),
		},
	}
	r.noOwnerCredential()
	return c, r.err()
}

// LoadMigrate reads the settings of "bdrouter migrate".
func LoadMigrate(getenv func(string) string) (Migrate, error) {
	r := reader{getenv: getenv}
	c := Migrate{LogLevel: r.logLevel(), DatabaseURL: r.databaseURL("MIGRATE_DATABASE_URL")}
	return c, r.err()
}

// DevSeed holds the settings of the development seed.
type DevSeed struct {
	DatabaseURL  Secret // role bdrouter_app
	APIKeyPepper Secret // the one of "bdrouter serve"
}

// LoadDevSeed reads the settings of the development seed. It refuses a pepper that is not
// a development placeholder, because then the database may not be a development one. As every
// process refuses a placeholder outside development, the seed runs in development only.
func LoadDevSeed(getenv func(string) string) (DevSeed, error) {
	r := reader{getenv: getenv}
	c := DevSeed{DatabaseURL: r.databaseURL("DATABASE_URL"), APIKeyPepper: r.pepper("API_KEY_PEPPER")}
	if v := getenv("API_KEY_PEPPER"); v != "" && !strings.HasPrefix(v, devPrefix) {
		r.fail("API_KEY_PEPPER", "must start with \""+devPrefix+"\": the seed is for development only")
	}
	return c, r.err()
}

// LoadInternalAddr reads the address of the internal listener, for the health check command.
func LoadInternalAddr(getenv func(string) string) (string, error) {
	r := reader{getenv: getenv}
	return r.internalAddr(), r.err()
}

// reader collects the problems found while reading variables.
type reader struct {
	getenv func(string) string
	errs   []error
}

func (r *reader) fail(name, rule string) {
	r.errs = append(r.errs, fmt.Errorf("%s %s", name, rule))
}

func (r *reader) err() error { return errors.Join(r.errs...) }

// noOwnerCredential keeps the owner role out of long-running processes: it can disable every
// protection in the database.
func (r *reader) noOwnerCredential() {
	if r.getenv("MIGRATE_DATABASE_URL") != "" {
		r.fail("MIGRATE_DATABASE_URL", "must not be given to a long-running process; only \"bdrouter migrate\" uses it")
	}
}

func (r *reader) required(name string) (string, bool) {
	v := r.getenv(name)
	if v == "" {
		r.fail(name, "is required")
	}
	return v, v != ""
}

func (r *reader) secret(name string) Secret {
	v, _ := r.required(name)
	r.noPlaceholder(name, v)
	return NewSecret(v)
}

// noPlaceholder refuses a development secret outside development. The secret may be a part of
// the value: a gateway credential has a prefix of its own, and a URL contains a password.
func (r *reader) noPlaceholder(name, value string) {
	if r.getenv(environment) != development && isPlaceholder(value) {
		r.fail(name, "has a development secret (\""+devPrefix+"\"), which is accepted only with "+environment+"="+development)
	}
}

func isPlaceholder(value string) bool {
	if strings.Contains(strings.ToLower(value), devPrefix) {
		return true
	}
	plain, err := url.PathUnescape(value) // a URL may hide it behind an escape such as %2D
	return err == nil && strings.Contains(strings.ToLower(plain), devPrefix)
}

func (r *reader) pepper(name string) Secret {
	v, ok := r.required(name)
	r.noPlaceholder(name, v)
	if ok && len(v) < minPepperBytes {
		r.fail(name, fmt.Sprintf("must be at least %d bytes long", minPepperBytes))
	}
	return NewSecret(v)
}

func (r *reader) databaseURL(name string) Secret {
	v, ok := r.required(name)
	if !ok {
		return Secret{}
	}
	r.noPlaceholder(name, v)
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" || u.Path == "" || u.Path == "/" {
		r.fail(name, "must be a URL of the form postgres://user:password@host:port/database")
		return Secret{}
	}
	return NewSecret(v)
}

func (r *reader) origin(name string) *url.URL {
	v, ok := r.required(name)
	if !ok {
		return nil
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		r.fail(name, "must be an http or https origin without credentials, path or query")
		return nil
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}
}

func (r *reader) name(name string) string {
	v, ok := r.required(name)
	if ok && strings.Trim(v, "abcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
		r.fail(name, "may contain only small letters, digits, - and _")
		return ""
	}
	return v
}

func (r *reader) internalAddr() string {
	return r.listenAddr("INTERNAL_LISTEN_ADDR", "127.0.0.1:9090")
}

func (r *reader) listenAddr(name, fallback string) string {
	v := r.getenv(name)
	if v == "" {
		return fallback
	}
	_, port, err := net.SplitHostPort(v)
	if err == nil {
		_, err = strconv.ParseUint(port, 10, 16)
	}
	if err != nil {
		r.fail(name, "must have the form host:port or :port")
	}
	return v
}

func (r *reader) positiveInt(name string, fallback int64) int64 {
	v := r.getenv(name)
	if v == "" {
		return fallback
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		r.fail(name, "must be a positive integer")
	}
	return n
}

// interval reads a pause such as "5s". The limits keep a job from spinning or falling asleep.
func (r *reader) interval(name string, fallback time.Duration) time.Duration {
	const shortest, longest = 100 * time.Millisecond, time.Hour
	v := r.getenv(name)
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < shortest || d > longest {
		r.fail(name, fmt.Sprintf("must be a duration from %s to %s, such as 5s", shortest, longest))
	}
	return d
}

func (r *reader) logLevel() slog.Level {
	switch strings.ToLower(r.getenv("LOG_LEVEL")) {
	case "debug":
		return slog.LevelDebug
	case "", "info":
		return slog.LevelInfo
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		r.fail("LOG_LEVEL", "must be debug, info, warn or error")
		return slog.LevelInfo
	}
}
