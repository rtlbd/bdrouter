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
	"net/mail"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	defaultMaxRequestBodyBytes = 10 << 20
	minPepperBytes             = 16
	minKeyBytes                = 32

	// devPrefix marks a secret that is only valid on a developer machine.
	devPrefix = "dev-only-"

	// A process accepts such a secret only when this variable says "development". Without the
	// variable, or with any other value, it refuses to start (docs/SECURITY.md section 10.4).
	environment = "BDROUTER_ENVIRONMENT"
	development = "development"
)

// Serve holds the settings of "bdrouter serve", which is the edge, the management API and the
// admin API in one process. Its jobs take theirs from LoadJobs.
type Serve struct {
	Edge  Edge
	API   API
	Admin Admin
}

// The roles of the database "bdrouter" (docs/SECURITY.md, section 9.1).
const (
	RoleOwner  = "bdrouter_owner"  // migrations and the development seed
	RoleApp    = "bdrouter_app"    // the processes that serve customers
	RoleWorker = "bdrouter_worker" // the background jobs: the rights of RoleApp and a few more
	RoleStaff  = "bdrouter_staff"  // the Admin API and the operator commands for staff
)

// Database is the address of the database with a credential, and the role that it must have. Whoever
// opens a connection checks that the server agrees: with the role of another process, a process would
// have rights that it must not have, or fail at some statement later.
type Database struct {
	Secret
	Role string
}

// Gateway holds what Core needs to reach the AI gateway.
type Gateway struct {
	BaseURL           *url.URL
	ManagedDefaultKey Secret // credential of the gateway profile "managed-default"
	CanaryProvider    string // a provider of that profile, by its name in the gateway
}

// Edge holds the settings of "bdrouter edge", the public Inference API.
type Edge struct {
	LogLevel            slog.Level
	Database            Database
	ValkeyURL           Secret
	InferenceAddr       string
	InternalAddr        string
	MaxRequestBodyBytes int64
	TrustedProxies      []netip.Prefix
	APIKeyPeppers       Keys
	AuthCacheKey        Secret // authenticates the cached API keys; no other process has it
	Limits              Limits
	Gateway             Gateway
}

// Limits are the limits of the Inference API that do not belong to one customer. The limits
// of an organization replace the defaults, and those of a key come on top.
type Limits struct {
	OrgRequestsPerMinute  int64
	OrgTokensPerMinute    int64
	OrgConcurrentRequests int64
	IPFailuresPerMinute   int64 // requests without a valid key, per client address
	MessagesPerRequest    int64
}

// API holds the settings of "bdrouter api", the Management API.
type API struct {
	LogLevel            slog.Level
	Database            Database
	ValkeyURL           Secret
	ManagementAddr      string
	InternalAddr        string
	MaxRequestBodyBytes int64
	TrustedProxies      []netip.Prefix
	APIKeyPeppers       Keys
	MaxActiveKeysPerOrg int64    // API keys of one organization that work at the same time
	Console             *url.URL // the origin of the customer console: links in emails, cross-site check
	Sessions            Sessions
	TOTPKeys            Keys
	Mail                Mail
}

// Admin holds the settings of "bdrouter admin", the Admin API.
type Admin struct {
	LogLevel            slog.Level
	Database            Database
	ValkeyURL           Secret
	AdminAddr           string
	InternalAddr        string
	MaxRequestBodyBytes int64
	TrustedProxies      []netip.Prefix
	Console             *url.URL // the origin of the staff console: cross-site check
	Sessions            Sessions
	TOTPKeys            Keys
}

// Sessions are the keys and the lifetimes of the sessions of one surface.
type Sessions struct {
	Key      Secret        // of the stored hashes of session tokens and email tokens
	CSRFKey  Secret        // of the CSRF tokens
	Idle     time.Duration // without a request
	Lifetime time.Duration // whatever happens
}

// Keys is a versioned secret. New values are made with the current version. The previous one,
// whose version is one lower, is set during a rotation only.
type Keys struct {
	Version  int
	Current  Secret
	Previous Secret // empty outside a rotation
}

// Mail says where Core hands over its email. There is no provider (OD-12), only the mail
// catcher of the development environment, so there is no credential.
type Mail struct {
	SMTPAddr string
	From     string
}

// Worker holds the settings of "bdrouter worker".
type Worker struct {
	LogLevel     slog.Level
	Database     Database
	InternalAddr string
	Gateway      Gateway // for the checks of routes
	Evidence     GatewayEvidence
	Intervals    Intervals

	// AuditHeadFile is where the head of the audit chain is exported to: a development
	// location outside the database, until the real one is decided (OD-11).
	AuditHeadFile string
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
	AuditExport    time.Duration
	AuditVerify    time.Duration // the incremental runs; full runs are daily
	CleanUp        time.Duration // expiry of keys and approval requests, retention
	RouteProbe     time.Duration // probes that staff requested
	DriftCheck     time.Duration // every active route
	GatewayCheck   time.Duration // the health of the gateway
	SpendCheck     time.Duration // what the providers cost
}

// Migrate holds the settings of "bdrouter migrate".
type Migrate struct {
	LogLevel slog.Level
	Database Database
}

// LoadServe reads the settings of "bdrouter serve" and reports every problem at once. One process
// with every secret and with the staff listener beside the public one is for a developer machine
// only (docs/SECURITY.md, section 10).
func LoadServe(getenv func(string) string) (Serve, error) {
	r := reader{getenv: getenv}
	if !r.development() {
		r.fail(environment, "must be "+development+" for \"bdrouter serve\": elsewhere each part is a process of its own (edge, api, admin, worker)")
	}
	c := Serve{Edge: r.edge(), API: r.api(), Admin: r.admin()}
	r.noOwnerCredential()
	return c, r.err()
}

// LoadEdge reads the settings of "bdrouter edge".
func LoadEdge(getenv func(string) string) (Edge, error) {
	r := reader{getenv: getenv}
	c := r.edge()
	r.noOwnerCredential()
	r.notFor("edge", gatewayAdmin, customerKeys, staffKeys, []string{staffDatabase, workerDatabase})
	return c, r.err()
}

// LoadAPI reads the settings of "bdrouter api".
func LoadAPI(getenv func(string) string) (API, error) {
	r := reader{getenv: getenv}
	c := r.api()
	r.noOwnerCredential()
	r.notFor("api", gatewayAdmin, gatewayProfile, staffKeys, []string{authCacheKey, staffDatabase, workerDatabase})
	return c, r.err()
}

// LoadAdmin reads the settings of "bdrouter admin".
func LoadAdmin(getenv func(string) string) (Admin, error) {
	r := reader{getenv: getenv}
	c := r.admin()
	r.noOwnerCredential()
	r.notFor("admin", gatewayAdmin, gatewayProfile, customerKeys, peppers, []string{authCacheKey, appDatabase, workerDatabase})
	return c, r.err()
}

const (
	// The addresses of the database, each with the credential of one role.
	appDatabase    = "DATABASE_URL"
	workerDatabase = "WORKER_DATABASE_URL"
	staffDatabase  = "STAFF_DATABASE_URL"
	ownerDatabase  = "MIGRATE_DATABASE_URL"

	authCacheKey = "AUTH_CACHE_MAC_KEY"

	valkeyAddress = "VALKEY_URL" // with a password
	pepper        = "API_KEY_PEPPER"

	gatewayAddress = "GATEWAY_BASE_URL"
	profileKey     = "GATEWAY_PROFILE_KEY_MANAGED_DEFAULT"

	// The variables of the gateway's administrative credential.
	adminUsername = "GATEWAY_ADMIN_USERNAME"
	adminPassword = "GATEWAY_ADMIN_PASSWORD"
)

// Groups of secrets that not every process may have (docs/SECURITY.md, section 10.3).
var (
	gatewayAdmin   = []string{adminUsername, adminPassword}
	gatewayProfile = []string{profileKey}
	customerKeys   = []string{"CUSTOMER_SESSION_KEY", "CUSTOMER_CSRF_KEY", "CUSTOMER_TOTP_KEY", "CUSTOMER_TOTP_KEY_PREVIOUS"}
	staffKeys      = []string{"STAFF_SESSION_KEY", "STAFF_CSRF_KEY", "STAFF_TOTP_KEY", "STAFF_TOTP_KEY_PREVIOUS"}
	peppers        = []string{pepper, pepper + "_PREVIOUS"}
)

// notFor refuses secrets of other processes. A process that customers or staff can reach must
// not hold more than it needs.
func (r *reader) notFor(command string, groups ...[]string) {
	for _, name := range slices.Concat(groups...) {
		if r.getenv(name) != "" {
			r.fail(name, "must not be given to \"bdrouter "+command+"\", which does not use it")
		}
	}
}

func (r *reader) edge() Edge {
	return Edge{
		LogLevel:            r.logLevel(),
		Database:            r.database(appDatabase, RoleApp),
		ValkeyURL:           r.valkeyURL(),
		InferenceAddr:       r.listenAddr("INFERENCE_LISTEN_ADDR", "127.0.0.1:8080"),
		InternalAddr:        r.internalAddr(),
		MaxRequestBodyBytes: r.maxRequestBody(),
		TrustedProxies:      r.trustedProxies(),
		APIKeyPeppers:       r.keys(pepper, minPepperBytes),
		AuthCacheKey:        r.key(authCacheKey, minKeyBytes),
		// Working defaults, chosen without a measurement (OD-15).
		Limits: Limits{
			OrgRequestsPerMinute:  r.positiveInt("DEFAULT_ORG_REQUESTS_PER_MINUTE", 300),
			OrgTokensPerMinute:    r.positiveInt("DEFAULT_ORG_TOKENS_PER_MINUTE", 1_000_000),
			OrgConcurrentRequests: r.positiveInt("DEFAULT_ORG_CONCURRENT_REQUESTS", 20),
			IPFailuresPerMinute:   r.positiveInt("IP_AUTH_FAILURES_PER_MINUTE", 600),
			MessagesPerRequest:    r.positiveInt("MAX_MESSAGES_PER_REQUEST", 2048),
		},
		Gateway: r.gateway(),
	}
}

func (r *reader) gateway() Gateway {
	return Gateway{
		BaseURL:           r.origin(gatewayAddress),
		ManagedDefaultKey: r.secret(profileKey),
		CanaryProvider:    r.name("GATEWAY_CANARY_PROVIDER"),
	}
}

func (r *reader) api() API {
	return API{
		LogLevel:            r.logLevel(),
		Database:            r.database(appDatabase, RoleApp),
		ValkeyURL:           r.valkeyURL(),
		ManagementAddr:      r.listenAddr("MANAGEMENT_LISTEN_ADDR", "127.0.0.1:8081"),
		InternalAddr:        r.internalAddr(),
		MaxRequestBodyBytes: r.maxRequestBody(),
		TrustedProxies:      r.trustedProxies(),
		APIKeyPeppers:       r.keys(pepper, minPepperBytes),
		MaxActiveKeysPerOrg: r.positiveInt("MAX_ACTIVE_API_KEYS_PER_ORG", 100), // a working default
		Console:             r.pageOrigin("CONSOLE_BASE_URL"),
		Sessions:            r.sessions("CUSTOMER", 14*24*time.Hour, 30*24*time.Hour),
		TOTPKeys:            r.keys("CUSTOMER_TOTP_KEY", minKeyBytes),
		Mail:                Mail{SMTPAddr: r.address("MAIL_SMTP_ADDR"), From: r.mailbox("MAIL_FROM")},
	}
}

func (r *reader) admin() Admin {
	return Admin{
		LogLevel:            r.logLevel(),
		Database:            r.database(staffDatabase, RoleStaff),
		ValkeyURL:           r.valkeyURL(),
		AdminAddr:           r.listenAddr("ADMIN_LISTEN_ADDR", "127.0.0.1:8082"),
		InternalAddr:        r.internalAddr(),
		MaxRequestBodyBytes: r.maxRequestBody(),
		TrustedProxies:      r.trustedProxies(),
		Console:             r.pageOrigin("ADMIN_BASE_URL"),
		Sessions:            r.sessions("STAFF", 30*time.Minute, 12*time.Hour),
		TOTPKeys:            r.keys("STAFF_TOTP_KEY", minKeyBytes),
	}
}

// sessions reads the keys and the lifetimes of a surface. The defaults are the working
// defaults of docs/SECURITY.md, section 20.2.
func (r *reader) sessions(surface string, idle, lifetime time.Duration) Sessions {
	const shortest, longest = time.Minute, 90 * 24 * time.Hour
	s := Sessions{
		Key:      r.key(surface+"_SESSION_KEY", minKeyBytes),
		CSRFKey:  r.key(surface+"_CSRF_KEY", minKeyBytes),
		Idle:     r.duration(surface+"_SESSION_IDLE_TIMEOUT", idle, shortest, longest),
		Lifetime: r.duration(surface+"_SESSION_LIFETIME", lifetime, shortest, longest),
	}
	if s.Idle > s.Lifetime {
		r.fail(surface+"_SESSION_IDLE_TIMEOUT", "must not be longer than "+surface+"_SESSION_LIFETIME")
	}
	if s.Key.Reveal() != "" && s.Key.Reveal() == s.CSRFKey.Reveal() {
		r.fail(surface+"_CSRF_KEY", "must differ from "+surface+"_SESSION_KEY")
	}
	return s
}

// LoadWorker reads the settings of "bdrouter worker".
func LoadWorker(getenv func(string) string) (Worker, error) {
	r := reader{getenv: getenv}
	c := r.worker()
	r.notFor("worker", customerKeys, staffKeys, peppers, []string{authCacheKey, valkeyAddress, appDatabase, staffDatabase})
	return c, r.err()
}

// LoadJobs reads the same settings for the jobs of "bdrouter serve", which has every secret.
func LoadJobs(getenv func(string) string) (Worker, error) {
	r := reader{getenv: getenv}
	c := r.worker()
	return c, r.err()
}

func (r *reader) worker() Worker {
	r.noOwnerCredential()
	gateway := r.gateway()
	return Worker{
		LogLevel:     r.logLevel(),
		Database:     r.database(workerDatabase, RoleWorker),
		InternalAddr: r.internalAddr(),
		Gateway:      gateway,
		Evidence: GatewayEvidence{
			BaseURL: gateway.BaseURL, Username: r.secret(adminUsername), Password: r.secret(adminPassword),
		},
		Intervals: Intervals{
			Settlement:     r.interval("SETTLEMENT_INTERVAL", 5*time.Second),
			Sweeper:        r.interval("SWEEPER_INTERVAL", 30*time.Second),
			Outbox:         r.interval("OUTBOX_INTERVAL", 5*time.Second),
			Reconciliation: r.interval("RECONCILIATION_INTERVAL", 5*time.Minute),
			AuditExport:    r.interval("AUDIT_EXPORT_INTERVAL", 5*time.Minute),
			AuditVerify:    r.interval("AUDIT_VERIFY_INTERVAL", 15*time.Minute),
			CleanUp:        r.interval("CLEAN_UP_INTERVAL", 15*time.Minute),
			RouteProbe:     r.interval("ROUTE_PROBE_INTERVAL", 2*time.Second),
			DriftCheck:     r.interval("DRIFT_CHECK_INTERVAL", 15*time.Minute),
			GatewayCheck:   r.interval("GATEWAY_CHECK_INTERVAL", time.Minute),
			SpendCheck:     r.interval("SPEND_CHECK_INTERVAL", time.Minute),
		},
		AuditHeadFile: r.path("AUDIT_HEAD_FILE"),
	}
}

// LoadMigrate reads the settings of "bdrouter migrate".
func LoadMigrate(getenv func(string) string) (Migrate, error) {
	r := reader{getenv: getenv}
	c := Migrate{LogLevel: r.logLevel(), Database: r.database(ownerDatabase, RoleOwner)}
	return c, r.err()
}

// Staff holds the settings of "bdrouter staff", which creates and resets staff users.
type Staff struct {
	LogLevel slog.Level
	Database Database
}

// LoadStaff reads the settings of "bdrouter staff".
func LoadStaff(getenv func(string) string) (Staff, error) {
	r := reader{getenv: getenv}
	c := Staff{LogLevel: r.logLevel(), Database: r.database(staffDatabase, RoleStaff)}
	r.noOwnerCredential()
	r.notFor("staff", []string{appDatabase, workerDatabase})
	return c, r.err()
}

// RotateTOTP holds the settings of "bdrouter staff rotate-totp-keys", the one command that
// gets the TOTP keys and the database credentials of both surfaces, and gets them for its run only.
type RotateTOTP struct {
	Staff
	Customers    Database // the secrets of customers are not for the role of staff
	StaffKeys    Keys
	CustomerKeys Keys
}

// LoadRotateTOTP reads the settings of "bdrouter staff rotate-totp-keys".
func LoadRotateTOTP(getenv func(string) string) (RotateTOTP, error) {
	r := reader{getenv: getenv}
	c := RotateTOTP{
		Staff:        Staff{LogLevel: r.logLevel(), Database: r.database(staffDatabase, RoleStaff)},
		Customers:    r.database(appDatabase, RoleApp),
		StaffKeys:    r.keys("STAFF_TOTP_KEY", minKeyBytes),
		CustomerKeys: r.keys("CUSTOMER_TOTP_KEY", minKeyBytes),
	}
	r.noOwnerCredential()
	r.notFor("staff rotate-totp-keys", []string{workerDatabase})
	if c.StaffKeys.Previous.Reveal() == "" && c.CustomerKeys.Previous.Reveal() == "" {
		r.fail("STAFF_TOTP_KEY_PREVIOUS", "or CUSTOMER_TOTP_KEY_PREVIOUS is required: without an old key there is nothing to rotate")
	}
	return c, r.err()
}

// DevSeed holds the settings of the development seed.
type DevSeed struct {
	Database     Database // of the owner: the seed writes what neither customers nor staff may
	APIKeyPepper Secret   // the one of "bdrouter serve"
}

// LoadDevSeed reads the settings of the development seed. It refuses a pepper that is not
// a development placeholder, because then the database may not be a development one. As every
// process refuses a placeholder outside development, the seed runs in development only.
func LoadDevSeed(getenv func(string) string) (DevSeed, error) {
	r := reader{getenv: getenv}
	c := DevSeed{Database: r.database(ownerDatabase, RoleOwner), APIKeyPepper: r.key(pepper, minPepperBytes)}
	if v := getenv(pepper); v != "" && !strings.HasPrefix(v, devPrefix) {
		r.fail(pepper, "must start with \""+devPrefix+"\": the seed is for development only")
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

func (r *reader) development() bool { return r.getenv(environment) == development }

// noOwnerCredential keeps the owner role out of every process but the migration: it can disable
// every protection in the database.
func (r *reader) noOwnerCredential() {
	if r.getenv(ownerDatabase) != "" {
		r.fail(ownerDatabase, "must be given to \"bdrouter migrate\" and the development seed only")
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
	if !r.development() && isPlaceholder(value) {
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

// key reads a required secret of a minimum length.
func (r *reader) key(name string, minBytes int) Secret {
	r.required(name)
	return r.optionalKey(name, minBytes)
}

func (r *reader) optionalKey(name string, minBytes int) Secret {
	v := r.getenv(name)
	r.noPlaceholder(name, v)
	if v != "" && len(v) < minBytes {
		r.fail(name, fmt.Sprintf("must be at least %d bytes long", minBytes))
	}
	return NewSecret(v)
}

// keys reads a versioned secret: NAME, NAME_VERSION (1 when unset) and, during a rotation,
// NAME_PREVIOUS.
func (r *reader) keys(name string, minBytes int) Keys {
	k := Keys{Version: 1, Current: r.key(name, minBytes), Previous: r.optionalKey(name+"_PREVIOUS", minBytes)}
	if v := r.getenv(name + "_VERSION"); v != "" {
		n, err := strconv.ParseUint(v, 10, 8) // the version is one byte of a ciphertext
		if err != nil || n == 0 {
			r.fail(name+"_VERSION", "must be a number from 1 to 255")
		}
		k.Version = int(n)
	}
	if k.Previous.Reveal() == "" {
		return k
	}
	if k.Version == 1 {
		r.fail(name+"_VERSION", "must be raised when "+name+"_PREVIOUS is set")
	}
	if k.Previous.Reveal() == k.Current.Reveal() {
		r.fail(name+"_PREVIOUS", "must differ from "+name)
	}
	return k
}

// database reads an address of the database, which must name the role.
func (r *reader) database(name, role string) Database {
	d := Database{Role: role}
	v, ok := r.required(name)
	if !ok {
		return d
	}
	r.noPlaceholder(name, v)
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" || u.Path == "" || u.Path == "/" {
		r.fail(name, "must be a URL of the form postgres://user:password@host:port/database")
		return d
	}
	d.Secret = NewSecret(v)
	parameters := u.Query()
	// Each of them can turn the login of a superuser into a session with the right role. That role has
	// a way back, and the process would hold the credential. The integration tests need "role".
	for _, parameter := range []string{"options", "role", "session_authorization", "user"} {
		if parameters.Has(parameter) && !r.development() {
			r.fail(name, "must not have the parameter "+parameter+" outside "+development+": the login itself must have the role "+role)
		}
	}
	named := u.User.Username()
	if other := parameters.Get("role"); other != "" { // the session begins with SET ROLE
		named = other
	}
	if named != role {
		r.fail(name, "must have the credential of the role "+role)
	}
	return d
}

// valkeyURL reads the address of Valkey with the user and the password of this process.
func (r *reader) valkeyURL() Secret {
	const name = valkeyAddress
	v, ok := r.required(name)
	if !ok {
		return Secret{}
	}
	r.noPlaceholder(name, v)
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "valkey" && u.Scheme != "valkeys") || u.Hostname() == "" || u.Port() == "" ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		r.fail(name, "must be a URL of the form valkey://user:password@host:port, or valkeys:// for TLS")
		return Secret{}
	}
	if password, _ := u.User.Password(); !r.development() && (u.User.Username() == "" || password == "") {
		r.fail(name, "must have the user and the password of this process outside "+development)
	}
	return NewSecret(v)
}

// pageOrigin reads the origin of a console. A page over plain HTTP would send the links with a
// token in them and the session cookie in the clear, and browsers do not store that cookie for it.
func (r *reader) pageOrigin(name string) *url.URL {
	u := r.origin(name)
	if u != nil && u.Scheme != "https" && !r.development() {
		r.fail(name, "must begin with https:// outside "+development)
	}
	return u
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

// address reads the host and the port of a server.
func (r *reader) address(name string) string {
	v, ok := r.required(name)
	if !ok {
		return ""
	}
	host, port, err := net.SplitHostPort(v)
	if err == nil {
		_, err = strconv.ParseUint(port, 10, 16)
	}
	if err != nil || host == "" {
		r.fail(name, "must have the form host:port")
	}
	return v
}

func (r *reader) mailbox(name string) string {
	v, ok := r.required(name)
	if !ok {
		return ""
	}
	if address, err := mail.ParseAddress(v); err != nil || address.Name != "" || address.Address != v {
		r.fail(name, "must be a plain email address")
	}
	return v
}

// trustedProxies reads a comma-separated list of networks. Behind a proxy that is not in it, all
// callers have the address of the proxy, and one of them can use up the limits of all. So
// outside development its absence must be said, with the word "none".
func (r *reader) trustedProxies() []netip.Prefix {
	const name = "TRUSTED_PROXIES"
	v := strings.TrimSpace(r.getenv(name))
	switch {
	case v == "none":
		return nil
	case v == "" && !r.development():
		r.fail(name, "is required: the networks of the reverse proxies, or \"none\" when callers connect directly")
	}
	var found []netip.Prefix
	for part := range strings.SplitSeq(v, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		network, err := netip.ParsePrefix(part)
		// With 0 bits everybody would be a proxy. IPv4 is written as IPv4, or no address would match.
		if err != nil || network.Bits() == 0 || network.Addr().Is4In6() {
			r.fail(name, "must be a comma-separated list of networks such as 10.0.0.0/8")
			return nil
		}
		found = append(found, network.Masked())
	}
	if v != "" && found == nil {
		r.fail(name, "has no network in it")
	}
	return found
}

func (r *reader) path(name string) string {
	v, ok := r.required(name)
	if ok && !filepath.IsAbs(v) {
		r.fail(name, "must be an absolute path")
	}
	return v
}

func (r *reader) maxRequestBody() int64 {
	return r.positiveInt("MAX_REQUEST_BODY_BYTES", defaultMaxRequestBodyBytes)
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
	return r.duration(name, fallback, 100*time.Millisecond, time.Hour)
}

func (r *reader) duration(name string, fallback, shortest, longest time.Duration) time.Duration {
	v := r.getenv(name)
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < shortest || d > longest {
		r.fail(name, fmt.Sprintf("must be a duration from %s to %s, such as %s", shortest, longest, fallback))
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
