// Package config loads cloud0's typed settings from the environment (and,
// for local development, from ./.env), validates them at startup and offers
// a redacted view safe to log. Secret values are never printed.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/joho/godotenv"
	"github.com/smallTechOrg/cloud0/internal/isoweek"
)

// Defaults for every optional variable (spec/architecture.md → Environment variables).
const (
	DefaultPort                = 8087
	DefaultBind                = "127.0.0.1"
	DefaultDBPath              = "./data/cloud0.db"
	DefaultFirstWeek           = "2026-W18"
	DefaultSettleHours         = 48
	DefaultPartitionMarginDays = 1
	DefaultLogLevel            = "info"
	DefaultSmokeWeek           = "2026-W42"
	DefaultE2EPort             = 8097
	DefaultCurrency            = "INR"
	DefaultLLMModel            = "anthropic/claude-sonnet-4-6"
	DefaultIaCBranch           = "main"
	DefaultIaCDir              = "gcp/{project}"
)

// Environment variables of the infrastructure-as-code write path: alerting
// changes are proposed as pull requests on a Terraform repository through a
// GitHub App. All optional; without the GitHub ones alerting is read-only.
const (
	EnvIaCRepo              = "CLOUD0_IAC_REPO"
	EnvIaCBranch            = "CLOUD0_IAC_BRANCH"
	EnvIaCDir               = "CLOUD0_IAC_DIR"
	EnvIaCAutomerge         = "CLOUD0_IAC_AUTOMERGE"
	EnvGitHubAppID          = "CLOUD0_GITHUB_APP_ID"
	EnvGitHubInstallationID = "CLOUD0_GITHUB_APP_INSTALLATION_ID"
	EnvGitHubAppKeyFile     = "CLOUD0_GITHUB_APP_KEY_FILE"
	EnvJobsAudience         = "CLOUD0_JOBS_AUDIENCE"
	EnvJobsInvokers         = "CLOUD0_JOBS_INVOKERS"
)

// Environment variables of Zer0 identity (the Zer0 identity contract v1):
// identity on MCP calls and "Sign in with Google" through Zer0.
const (
	EnvZer0Issuer       = "CLOUD0_ZER0_ISSUER"
	EnvZer0ClientID     = "CLOUD0_ZER0_CLIENT_ID"
	EnvZer0ClientSecret = "CLOUD0_ZER0_CLIENT_SECRET"
	EnvZer0Tenant       = "CLOUD0_ZER0_TENANT"
	EnvRequireIdentity  = "CLOUD0_REQUIRE_IDENTITY"
	EnvLegacyLogin      = "CLOUD0_LEGACY_LOGIN"
)

// tenantPattern is a Zer0 tenant slug.
var tenantPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,30}$`)

// TablePattern is the shape a fully-qualified BigQuery table id must have.
var TablePattern = regexp.MustCompile(`^[A-Za-z0-9-]+\.[A-Za-z0-9_]+\.[A-Za-z0-9_]+$`)

var currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)

// repoPattern is a GitHub "owner/repo".
var repoPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})/[A-Za-z0-9._-]{1,100}$`)

// branchPattern is a conservative git branch name.
var branchPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)

// Config is the validated runtime configuration.
type Config struct {
	// CredentialsPath is GOOGLE_APPLICATION_CREDENTIALS. It is a secret
	// location and is never printed; Redacted() reports only set/unset.
	CredentialsPath string

	Projects           []string
	BillingAccountID   string
	BillingExportTable string
	BigQueryProject    string

	Port   int
	Bind   string
	DBPath string

	// DatabaseURL (CLOUD0_DATABASE_URL), when set, is the Postgres database
	// used instead of the SQLite file at DBPath (Cloud Run uses Cloud SQL).
	// It holds a password: never printed; Redacted() reports only set/unset.
	DatabaseURL string

	FirstWeek           isoweek.Week
	SettleHours         int
	PartitionMarginDays int
	LogLevel            string

	// Currency is the ISO 4217 code of the billing export's money values
	// (CLOUD0_CURRENCY). Display-only: no conversion is ever applied.
	Currency string

	// CostColumns (CLOUD0_COST_COLUMNS) pins the Cost table's service columns
	// and VendorColumns (CLOUD0_VENDOR_COLUMNS) adds vendor stub columns;
	// both empty = dynamic columns from the billing data. The grammar lives in
	// costtable.ParseLayout, which cmd/cloud0 validates at start-up.
	CostColumns   string
	VendorColumns string

	// OpenRouterAPIKey (CLOUD0_OPENROUTER_API_KEY) enables the optional,
	// off-by-default LLM rule proposer. A secret: never printed; Redacted()
	// reports only set/unset. LLMModel (CLOUD0_LLM_MODEL) is its model slug.
	OpenRouterAPIKey string
	LLMModel         string

	// Password (CLOUD0_PASSWORD), when set, puts every page and API call
	// behind it: browsers sign in on /login, scripts may use HTTP Basic auth
	// with no username. Unset = no login, for local use. A secret: never
	// printed; Redacted() reports only set/unset.
	Password string

	// IaC write path (spec/api.md → Alerts additions → Writes go through the
	// infra repo). IaCRepo is "owner/repo"; IaCBranch the base branch the
	// infra CI applies from; IaCDir the path template of a project's Terraform
	// root ("{project}" is replaced by the project id). The GitHub App key file
	// is a secret location: never printed; Redacted() reports only set/unset.
	IaCRepo              string
	IaCBranch            string
	IaCDir               string
	IaCAutomerge         bool
	GitHubAppID          int64
	GitHubInstallationID int64
	GitHubAppKeyFile     string

	// JobsAudiences (CLOUD0_JOBS_AUDIENCE, comma-separated) are the audiences
	// a Google OIDC ID token may carry to call /api/jobs/* (one per job when
	// each Cloud Scheduler job uses its own URL as audience, or one shared
	// value); JobsInvokers (CLOUD0_JOBS_INVOKERS) are the service-account
	// emails allowed to. Either empty = jobs disabled.
	JobsAudiences []string
	JobsInvokers  []string
	// MCPTokens (CLOUD0_MCP_TOKEN, comma-separated) are the bearer tokens that
	// may call the read-only MCP endpoint POST /mcp. Empty = endpoint disabled
	// (always 401).
	MCPTokens []string
	// PublicURL (CLOUD0_PUBLIC_URL) is the address people open cloud0 at, with
	// no trailing slash (https://cloud0.example.com). MCP results link to the
	// dashboard with it; empty = results carry no `url`.
	PublicURL string

	// Zer0 identity (spec/architecture.md → Zer0 identity). Zer0Issuer and
	// Zer0Tenant turn on verification of X-Zer0-Identity on /mcp; with
	// Zer0ClientID and Zer0ClientSecret too, "Sign in with Google" through
	// Zer0 replaces the password on the web. Zer0ClientSecret is a secret:
	// never printed; Redacted() reports only set/unset.
	Zer0Issuer       string
	Zer0ClientID     string
	Zer0ClientSecret string
	Zer0Tenant       string
	// RequireIdentity (CLOUD0_REQUIRE_IDENTITY) refuses MCP tool calls
	// without a valid X-Zer0-Identity header; false (default) lets them run
	// as before, logged as "no identity".
	RequireIdentity bool
	// LegacyLogin (CLOUD0_LEGACY_LOGIN) keeps CLOUD0_PASSWORD working as a
	// break-glass sign-in while Zer0 sign-in is on. Without Zer0 sign-in the
	// password works as before whatever this says.
	LegacyLogin bool

	// Test-only knobs, read here so every variable has one home.
	SmokeWeek isoweek.Week
	E2EPort   int
}

// ValidationError names the offending variable so the message can point at .env.example.
type ValidationError struct {
	Variable string
	Reason   string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("config: %s %s (see .env.example)", e.Variable, e.Reason)
}

// LoadDotEnv loads ./.env from the working directory when present, never
// overriding variables that are already set. A missing file is not an error.
func LoadDotEnv() error {
	if _, err := os.Stat(".env"); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("config: stat .env: %w", err)
	}
	if err := godotenv.Load(".env"); err != nil {
		return fmt.Errorf("config: load .env: %w", err)
	}
	return nil
}

// Load builds a Config from the given lookup (typically os.Getenv) and
// validates it. Parsing and validation errors are *ValidationError values.
func Load(getenv func(string) string) (Config, error) {
	get := func(k string) string { return strings.TrimSpace(getenv(k)) }
	var cfg Config
	var errs []error

	cfg.CredentialsPath = get("GOOGLE_APPLICATION_CREDENTIALS")
	cfg.BillingAccountID = get("CLOUD0_BILLING_ACCOUNT_ID")

	cfg.Projects = splitList(get("CLOUD0_GCP_PROJECTS"))
	if len(cfg.Projects) == 0 {
		errs = append(errs, &ValidationError{"CLOUD0_GCP_PROJECTS", "is required: a comma-separated list of billed project IDs"})
	}

	cfg.BillingExportTable = get("CLOUD0_BILLING_EXPORT_TABLE")
	switch {
	case cfg.BillingExportTable == "":
		errs = append(errs, &ValidationError{"CLOUD0_BILLING_EXPORT_TABLE", "is required: the fully-qualified project.dataset.table of the billing export"})
	case !TablePattern.MatchString(cfg.BillingExportTable):
		errs = append(errs, &ValidationError{"CLOUD0_BILLING_EXPORT_TABLE", "must match project.dataset.table (letters, digits, '-' in the project, '_' in dataset and table)"})
	}

	cfg.BigQueryProject = get("CLOUD0_BIGQUERY_PROJECT")
	if cfg.BigQueryProject == "" {
		errs = append(errs, &ValidationError{"CLOUD0_BIGQUERY_PROJECT", "is required: the project that runs BigQuery jobs"})
	}

	port, portVar, err := loadPort(get)
	if err != nil {
		errs = append(errs, &ValidationError{portVar, err.Error()})
	}
	cfg.Port = port

	cfg.Bind = get("CLOUD0_BIND")
	if cfg.Bind == "" {
		cfg.Bind = DefaultBind
	}

	cfg.DBPath = get("CLOUD0_DB_PATH")
	if cfg.DBPath == "" {
		cfg.DBPath = DefaultDBPath
	}
	if IsPostgresURL(cfg.DBPath) {
		// It would work (store.Open accepts either), but DBPath is logged as is, password included.
		errs = append(errs, &ValidationError{"CLOUD0_DB_PATH", "is a SQLite file path; put a Postgres URL in CLOUD0_DATABASE_URL instead"})
	}
	cfg.DatabaseURL = get("CLOUD0_DATABASE_URL")
	if cfg.DatabaseURL != "" && !IsPostgresURL(cfg.DatabaseURL) {
		errs = append(errs, &ValidationError{"CLOUD0_DATABASE_URL", "must be a Postgres URL (postgres://user:password@host:5432/db?sslmode=require), or unset to use CLOUD0_DB_PATH"})
	}

	cfg.FirstWeek, err = loadWeek(get, "CLOUD0_FIRST_WEEK", DefaultFirstWeek)
	if err != nil {
		errs = append(errs, err)
	}

	cfg.SettleHours, err = loadInt(get, "CLOUD0_SETTLE_HOURS", DefaultSettleHours, 0)
	if err != nil {
		errs = append(errs, err)
	}

	cfg.PartitionMarginDays, err = loadInt(get, "CLOUD0_PARTITION_MARGIN_DAYS", DefaultPartitionMarginDays, 0)
	if err != nil {
		errs = append(errs, err)
	}

	cfg.LogLevel = strings.ToLower(get("CLOUD0_LOG_LEVEL"))
	if cfg.LogLevel == "" {
		cfg.LogLevel = DefaultLogLevel
	}
	switch cfg.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		errs = append(errs, &ValidationError{"CLOUD0_LOG_LEVEL", fmt.Sprintf("must be one of debug|info|warn|error, got %q", cfg.LogLevel)})
	}

	cfg.Currency = strings.ToUpper(get("CLOUD0_CURRENCY"))
	if cfg.Currency == "" {
		cfg.Currency = DefaultCurrency
	}
	if !currencyPattern.MatchString(cfg.Currency) {
		errs = append(errs, &ValidationError{"CLOUD0_CURRENCY", fmt.Sprintf("must be a 3-letter ISO 4217 code like INR or USD, got %q", get("CLOUD0_CURRENCY"))})
	}

	cfg.CostColumns = get("CLOUD0_COST_COLUMNS")
	cfg.VendorColumns = get("CLOUD0_VENDOR_COLUMNS")

	cfg.OpenRouterAPIKey = get("CLOUD0_OPENROUTER_API_KEY")
	cfg.Password = get("CLOUD0_PASSWORD")
	cfg.LLMModel = get("CLOUD0_LLM_MODEL")
	if cfg.LLMModel == "" {
		cfg.LLMModel = DefaultLLMModel
	}

	errs = append(errs, loadIaC(get, &cfg)...)

	cfg.MCPTokens = splitList(get("CLOUD0_MCP_TOKEN"))
	cfg.PublicURL = strings.TrimRight(get("CLOUD0_PUBLIC_URL"), "/")
	if cfg.PublicURL != "" {
		u, perr := url.Parse(cfg.PublicURL)
		if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			errs = append(errs, &ValidationError{"CLOUD0_PUBLIC_URL", "must be an absolute http(s) URL without query or fragment, like https://cloud0.example.com"})
		}
	}
	cfg.JobsAudiences = splitList(get(EnvJobsAudience))
	cfg.JobsInvokers = splitList(get(EnvJobsInvokers))
	for _, e := range cfg.JobsInvokers {
		if !strings.Contains(e, "@") || strings.ContainsAny(e, " \t") {
			errs = append(errs, &ValidationError{EnvJobsInvokers, fmt.Sprintf("must be a comma-separated list of service-account emails, got %q", e)})
			break
		}
	}

	errs = append(errs, loadZer0(get, &cfg)...)

	cfg.SmokeWeek, err = loadWeek(get, "CLOUD0_SMOKE_WEEK", DefaultSmokeWeek)
	if err != nil {
		errs = append(errs, err)
	}

	cfg.E2EPort, err = loadInt(get, "CLOUD0_E2E_PORT", DefaultE2EPort, 1)
	if err != nil {
		errs = append(errs, err)
	} else if cfg.E2EPort > 65535 {
		errs = append(errs, &ValidationError{"CLOUD0_E2E_PORT", "must be a port number 1–65535"})
	}

	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return cfg, nil
}

// Redacted returns the configuration as key/value pairs suitable for logging.
// The credentials path is reported only as "set" or "unset (ADC)".
func (c Config) Redacted() map[string]any {
	creds := "unset (ADC)"
	if c.CredentialsPath != "" {
		creds = "set"
	}
	orKey := "unset"
	if c.OpenRouterAPIKey != "" {
		orKey = "set"
	}
	password := "unset"
	if c.Password != "" {
		password = "set"
	}
	databaseURL := "unset"
	if c.DatabaseURL != "" {
		databaseURL = "set"
	}
	appKey := "unset"
	if c.GitHubAppKeyFile != "" {
		appKey = "set"
	}
	zer0Secret := "unset"
	if c.Zer0ClientSecret != "" {
		zer0Secret = "set"
	}
	return map[string]any{
		"zer0_issuer":           c.Zer0Issuer,
		"zer0_tenant":           c.Zer0Tenant,
		"zer0_client_id":        c.Zer0ClientID,
		"zer0_client_secret":    zer0Secret,
		"zer0_sign_in":          c.Zer0WebConfigured(),
		"require_identity":      c.RequireIdentity,
		"legacy_login":          c.LegacyLogin,
		"iac_repo":              c.IaCRepo,
		"iac_branch":            c.IaCBranch,
		"iac_dir":               c.IaCDir,
		"iac_automerge":         c.IaCAutomerge,
		"iac_writes":            c.IaCConfigured(),
		"github_app_key_file":   appKey,
		"jobs_audience_set":     len(c.JobsAudiences) > 0,
		"jobs_invokers":         len(c.JobsInvokers),
		"mcp_enabled":           len(c.MCPTokens) > 0,
		"public_url":            c.PublicURL,
		"openrouter_api_key":    orKey,
		"password":              password,
		"llm_model":             c.LLMModel,
		"credentials":           creds,
		"projects":              c.Projects,
		"billing_account_set":   c.BillingAccountID != "",
		"billing_export_table":  c.BillingExportTable,
		"bigquery_project":      c.BigQueryProject,
		"port":                  c.Port,
		"bind":                  c.Bind,
		"db_path":               c.DBPath,
		"database_url":          databaseURL,
		"first_week":            c.FirstWeek.String(),
		"settle_hours":          c.SettleHours,
		"partition_margin_days": c.PartitionMarginDays,
		"log_level":             c.LogLevel,
		"currency":              c.Currency,
		"cost_columns":          layoutMode(c.CostColumns),
		"vendor_columns":        c.VendorColumns,
	}
}

func layoutMode(columns string) string {
	if strings.TrimSpace(columns) == "" {
		return "dynamic"
	}
	return columns
}

// loadIaC reads the IaC/GitHub App variables. Values that are set must be
// well-formed; a partial set is not an error (writes stay disabled and
// IaCMissing names what is left to set).
func loadIaC(get func(string) string, cfg *Config) []error {
	var errs []error
	cfg.IaCRepo = get(EnvIaCRepo)
	if cfg.IaCRepo != "" && !repoPattern.MatchString(cfg.IaCRepo) {
		errs = append(errs, &ValidationError{EnvIaCRepo, fmt.Sprintf("must be a GitHub repository as owner/repo, got %q", cfg.IaCRepo)})
	}
	cfg.IaCBranch = get(EnvIaCBranch)
	if cfg.IaCBranch == "" {
		cfg.IaCBranch = DefaultIaCBranch
	}
	if !branchPattern.MatchString(cfg.IaCBranch) || strings.Contains(cfg.IaCBranch, "..") {
		errs = append(errs, &ValidationError{EnvIaCBranch, fmt.Sprintf("must be a branch name like main, got %q", cfg.IaCBranch)})
	}
	cfg.IaCDir = strings.Trim(get(EnvIaCDir), "/")
	if cfg.IaCDir == "" {
		cfg.IaCDir = DefaultIaCDir
	}
	if strings.Contains(cfg.IaCDir, "..") || strings.ContainsAny(cfg.IaCDir, "\\ \t") {
		errs = append(errs, &ValidationError{EnvIaCDir, fmt.Sprintf("must be a relative path inside the repository like gcp/{project}, got %q", cfg.IaCDir)})
	}
	cfg.IaCAutomerge = true
	if raw := get(EnvIaCAutomerge); raw != "" {
		b, err := strconv.ParseBool(raw)
		if err != nil {
			errs = append(errs, &ValidationError{EnvIaCAutomerge, fmt.Sprintf("must be true or false, got %q", raw)})
		}
		cfg.IaCAutomerge = b
	}
	var err error
	if cfg.GitHubAppID, err = loadID(get, EnvGitHubAppID); err != nil {
		errs = append(errs, err)
	}
	if cfg.GitHubInstallationID, err = loadID(get, EnvGitHubInstallationID); err != nil {
		errs = append(errs, err)
	}
	cfg.GitHubAppKeyFile = get(EnvGitHubAppKeyFile)
	return errs
}

func loadID(get func(string) string, name string) (int64, error) {
	raw := get(name)
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 1 {
		return 0, &ValidationError{name, fmt.Sprintf("must be a positive integer, got %q", raw)}
	}
	return n, nil
}

// IaCMissing lists the variables still needed before cloud0 can open pull
// requests on the infra repository (empty = writes are configured).
func (c Config) IaCMissing() []string {
	var out []string
	if c.IaCRepo == "" {
		out = append(out, EnvIaCRepo)
	}
	if c.GitHubAppID == 0 {
		out = append(out, EnvGitHubAppID)
	}
	if c.GitHubInstallationID == 0 {
		out = append(out, EnvGitHubInstallationID)
	}
	if c.GitHubAppKeyFile == "" {
		out = append(out, EnvGitHubAppKeyFile)
	}
	return out
}

// IaCConfigured reports whether every IaC/GitHub App variable is set.
func (c Config) IaCConfigured() bool { return len(c.IaCMissing()) == 0 }

// IaCProjectDir is the Terraform root of project inside the infra repository.
func (c Config) IaCProjectDir(project string) string {
	dir := c.IaCDir
	if dir == "" {
		dir = DefaultIaCDir
	}
	return strings.ReplaceAll(dir, "{project}", project)
}

// JobsConfigured reports whether /api/v1/jobs/* can authenticate callers.
func (c Config) JobsConfigured() bool { return len(c.JobsAudiences) > 0 && len(c.JobsInvokers) > 0 }

// loadZer0 reads and cross-checks the Zer0 variables. All unset = Zer0 off.
func loadZer0(get func(string) string, cfg *Config) []error {
	var errs []error
	cfg.Zer0Issuer = strings.TrimRight(get(EnvZer0Issuer), "/")
	cfg.Zer0ClientID = get(EnvZer0ClientID)
	cfg.Zer0ClientSecret = get(EnvZer0ClientSecret)
	cfg.Zer0Tenant = get(EnvZer0Tenant)
	if cfg.Zer0Issuer != "" {
		u, err := url.Parse(cfg.Zer0Issuer)
		loopback := err == nil && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")
		if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || !(u.Scheme == "https" || (u.Scheme == "http" && loopback)) {
			errs = append(errs, &ValidationError{EnvZer0Issuer, "must be Zer0's public https URL without query or fragment, like https://zer0.example.com"})
		}
		if cfg.Zer0Tenant == "" {
			errs = append(errs, &ValidationError{EnvZer0Tenant, "is required with " + EnvZer0Issuer + ": the Zer0 tenant this cloud0 serves, e.g. smalltech"})
		}
	}
	if cfg.Zer0Tenant != "" {
		if !tenantPattern.MatchString(cfg.Zer0Tenant) {
			errs = append(errs, &ValidationError{EnvZer0Tenant, fmt.Sprintf("must be a tenant slug like smalltech, got %q", cfg.Zer0Tenant)})
		}
		if cfg.Zer0Issuer == "" {
			errs = append(errs, &ValidationError{EnvZer0Issuer, "is required with " + EnvZer0Tenant})
		}
	}
	if cfg.Zer0ClientID != "" || cfg.Zer0ClientSecret != "" {
		if cfg.Zer0ClientID == "" || cfg.Zer0ClientSecret == "" || cfg.Zer0Issuer == "" || cfg.Zer0Tenant == "" {
			errs = append(errs, &ValidationError{EnvZer0ClientID, "Zer0 sign-in needs all of " + EnvZer0Issuer + ", " + EnvZer0ClientID + ", " + EnvZer0ClientSecret + " and " + EnvZer0Tenant})
		}
		if cfg.PublicURL == "" {
			errs = append(errs, &ValidationError{"CLOUD0_PUBLIC_URL", "is required with Zer0 sign-in: the redirect URI is CLOUD0_PUBLIC_URL/auth/zer0/callback"})
		}
	}
	var err error
	if cfg.RequireIdentity, err = loadBool(get, EnvRequireIdentity); err != nil {
		errs = append(errs, err)
	} else if cfg.RequireIdentity && cfg.Zer0Issuer == "" {
		errs = append(errs, &ValidationError{EnvRequireIdentity, "needs " + EnvZer0Issuer + " and " + EnvZer0Tenant + " to verify identities"})
	}
	if cfg.LegacyLogin, err = loadBool(get, EnvLegacyLogin); err != nil {
		errs = append(errs, err)
	} else if cfg.LegacyLogin && cfg.Password == "" {
		errs = append(errs, &ValidationError{EnvLegacyLogin, "needs CLOUD0_PASSWORD (the break-glass password)"})
	}
	return errs
}

func loadBool(get func(string) string, name string) (bool, error) {
	raw := get(name)
	if raw == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(raw)
	if err != nil {
		return false, &ValidationError{name, fmt.Sprintf("must be true or false, got %q", raw)}
	}
	return b, nil
}

// Zer0IdentityConfigured reports whether X-Zer0-Identity can be verified.
func (c Config) Zer0IdentityConfigured() bool { return c.Zer0Issuer != "" && c.Zer0Tenant != "" }

// Zer0WebConfigured reports whether "Sign in with Google" through Zer0 is on.
func (c Config) Zer0WebConfigured() bool {
	return c.Zer0IdentityConfigured() && c.Zer0ClientID != "" && c.Zer0ClientSecret != ""
}

// PasswordLogin reports whether CLOUD0_PASSWORD signs people in: always when
// it is set and Zer0 sign-in is off, else only with CLOUD0_LEGACY_LOGIN=true.
func (c Config) PasswordLogin() bool {
	return c.Password != "" && (!c.Zer0WebConfigured() || c.LegacyLogin)
}

// IsPostgresURL reports whether s is a Postgres connection URL (what
// CLOUD0_DATABASE_URL holds) rather than a SQLite file path.
func IsPostgresURL(s string) bool {
	return strings.HasPrefix(s, "postgres://") || strings.HasPrefix(s, "postgresql://")
}

// DatabaseTarget is what store.Open opens: the Postgres URL when
// CLOUD0_DATABASE_URL is set, else the SQLite file.
func (c Config) DatabaseTarget() string {
	if c.DatabaseURL != "" {
		return c.DatabaseURL
	}
	return c.DBPath
}

// Addr is the host:port the HTTP server listens on.
func (c Config) Addr() string { return fmt.Sprintf("%s:%d", c.Bind, c.Port) }

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// loadPort honours CLOUD0_PORT, then PORT (Cloud Run), then the default.
func loadPort(get func(string) string) (int, string, error) {
	name := "CLOUD0_PORT"
	raw := get(name)
	if raw == "" {
		if p := get("PORT"); p != "" {
			name, raw = "PORT", p
		}
	}
	if raw == "" {
		return DefaultPort, name, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > 65535 {
		return 0, name, fmt.Errorf("must be a port number 1–65535, got %q", raw)
	}
	return n, name, nil
}

func loadInt(get func(string) string, name string, def, min int) (int, error) {
	raw := get(name)
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < min {
		return 0, &ValidationError{name, fmt.Sprintf("must be an integer >= %d, got %q", min, raw)}
	}
	return n, nil
}

func loadWeek(get func(string) string, name, def string) (isoweek.Week, error) {
	raw := get(name)
	if raw == "" {
		raw = def
	}
	w, err := isoweek.Parse(raw)
	if err != nil {
		return isoweek.Week{}, &ValidationError{name, fmt.Sprintf("must be an ISO week like 2026-W18, got %q", raw)}
	}
	return w, nil
}
