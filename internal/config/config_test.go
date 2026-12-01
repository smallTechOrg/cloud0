package config

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func minimal() map[string]string {
	return map[string]string{
		"CLOUD0_GCP_PROJECTS":         "project-a, project-b",
		"CLOUD0_BILLING_EXPORT_TABLE": "my-project.my_dataset.my_table",
		"CLOUD0_BIGQUERY_PROJECT":     "my-project",
	}
}

func TestLoad_AppliesDefaultsForOptionalVariables(t *testing.T) {
	cfg, err := Load(env(minimal()))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := strings.Join(cfg.Projects, "|"); got != "project-a|project-b" {
		t.Errorf("Projects = %q", got)
	}
	if cfg.Port != 8087 || cfg.Bind != "127.0.0.1" || cfg.Addr() != "127.0.0.1:8087" {
		t.Errorf("port/bind defaults wrong: %d %q", cfg.Port, cfg.Bind)
	}
	if cfg.DBPath != "./data/cloud0.db" {
		t.Errorf("DBPath = %q", cfg.DBPath)
	}
	if cfg.FirstWeek.String() != "2026-W18" || cfg.SmokeWeek.String() != "2026-W42" {
		t.Errorf("weeks = %s %s", cfg.FirstWeek, cfg.SmokeWeek)
	}
	if cfg.SettleHours != 48 || cfg.PartitionMarginDays != 1 || cfg.LogLevel != "info" || cfg.E2EPort != 8097 || cfg.Currency != "INR" {
		t.Errorf("optional defaults wrong: %+v", cfg)
	}
	if cfg.CredentialsPath != "" || cfg.BillingAccountID != "" {
		t.Errorf("optional strings should be empty")
	}
}

func TestLoad_ReadsEveryVariable(t *testing.T) {
	m := minimal()
	m["GOOGLE_APPLICATION_CREDENTIALS"] = "/outside/repo/key.json"
	m["CLOUD0_BILLING_ACCOUNT_ID"] = "XXXXXX-XXXXXX-XXXXXX"
	m["CLOUD0_PORT"] = "9000"
	m["CLOUD0_BIND"] = "0.0.0.0"
	m["CLOUD0_DB_PATH"] = "/tmp/x.db"
	m["CLOUD0_FIRST_WEEK"] = "2026-W20"
	m["CLOUD0_SETTLE_HOURS"] = "72"
	m["CLOUD0_PARTITION_MARGIN_DAYS"] = "2"
	m["CLOUD0_LOG_LEVEL"] = "DEBUG"
	m["CLOUD0_SMOKE_WEEK"] = "2026-W40"
	m["CLOUD0_E2E_PORT"] = "8111"
	m["CLOUD0_CURRENCY"] = "usd"
	cfg, err := Load(env(m))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.CredentialsPath != "/outside/repo/key.json" || cfg.BillingAccountID != "XXXXXX-XXXXXX-XXXXXX" {
		t.Errorf("strings not read: %+v", cfg)
	}
	if cfg.Port != 9000 || cfg.Bind != "0.0.0.0" || cfg.DBPath != "/tmp/x.db" {
		t.Errorf("net/db not read: %+v", cfg)
	}
	if cfg.FirstWeek.String() != "2026-W20" || cfg.SettleHours != 72 || cfg.PartitionMarginDays != 2 {
		t.Errorf("week/settle not read: %+v", cfg)
	}
	if cfg.LogLevel != "debug" || cfg.SmokeWeek.String() != "2026-W40" || cfg.E2EPort != 8111 || cfg.Currency != "USD" {
		t.Errorf("level/smoke/e2e not read: %+v", cfg)
	}
}

func TestLoad_FallsBackToPORTWhenCLOUD0_PORTUnset(t *testing.T) {
	m := minimal()
	m["PORT"] = "8080"
	cfg, err := Load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port != 8080 {
		t.Fatalf("Port = %d, want 8080 from PORT", cfg.Port)
	}
	m["CLOUD0_PORT"] = "8087"
	cfg, err = Load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port != 8087 {
		t.Fatalf("CLOUD0_PORT should win over PORT, got %d", cfg.Port)
	}
}

func TestLoad_ReportsEveryMissingRequiredVariable(t *testing.T) {
	_, err := Load(env(map[string]string{}))
	if err == nil {
		t.Fatal("expected error for empty env")
	}
	msg := err.Error()
	for _, v := range []string{"CLOUD0_GCP_PROJECTS", "CLOUD0_BILLING_EXPORT_TABLE", "CLOUD0_BIGQUERY_PROJECT"} {
		if !strings.Contains(msg, v) {
			t.Errorf("error does not name %s: %s", v, msg)
		}
	}
	if !strings.Contains(msg, ".env.example") {
		t.Errorf("error should point at .env.example: %s", msg)
	}
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Errorf("error is not a *ValidationError chain: %T", err)
	}
}

func TestLoad_RejectsInvalidValues(t *testing.T) {
	cases := []struct {
		name  string
		key   string
		value string
	}{
		{"table missing dataset", "CLOUD0_BILLING_EXPORT_TABLE", "project.table"},
		{"table with backticks", "CLOUD0_BILLING_EXPORT_TABLE", "`p.d.t`"},
		{"table with spaces", "CLOUD0_BILLING_EXPORT_TABLE", "p.d.t x"},
		{"port not numeric", "CLOUD0_PORT", "eighty"},
		{"port zero", "CLOUD0_PORT", "0"},
		{"port too big", "CLOUD0_PORT", "70000"},
		{"first week malformed", "CLOUD0_FIRST_WEEK", "2026-18"},
		{"first week nonexistent", "CLOUD0_FIRST_WEEK", "2027-W53"},
		{"settle negative", "CLOUD0_SETTLE_HOURS", "-1"},
		{"settle not int", "CLOUD0_SETTLE_HOURS", "2d"},
		{"margin negative", "CLOUD0_PARTITION_MARGIN_DAYS", "-2"},
		{"log level unknown", "CLOUD0_LOG_LEVEL", "verbose"},
		{"smoke week bad", "CLOUD0_SMOKE_WEEK", "W42"},
		{"currency too long", "CLOUD0_CURRENCY", "RUPEES"},
		{"currency digits", "CLOUD0_CURRENCY", "I2R"},
		{"currency symbol", "CLOUD0_CURRENCY", "₹"},
		{"e2e port bad", "CLOUD0_E2E_PORT", "99999"},
		{"database URL not Postgres", "CLOUD0_DATABASE_URL", "mysql://u:p@h/db"},
		{"public URL without scheme", "CLOUD0_PUBLIC_URL", "cloud0.example.com"},
		{"public URL not http", "CLOUD0_PUBLIC_URL", "ftp://cloud0.example.com"},
		{"public URL with fragment", "CLOUD0_PUBLIC_URL", "https://cloud0.example.com/#cost"},
		{"Postgres URL in the SQLite path", "CLOUD0_DB_PATH", "postgres://u:placeholder@h:5432/db"},
	}
	for _, c := range cases {
		m := minimal()
		m[c.key] = c.value
		_, err := Load(env(m))
		if err == nil {
			t.Errorf("%s: accepted %s=%q", c.name, c.key, c.value)
			continue
		}
		if !strings.Contains(err.Error(), c.key) {
			t.Errorf("%s: error does not name %s: %v", c.name, c.key, err)
		}
	}
}

func TestLoad_TrimsAndDropsEmptyProjectEntries(t *testing.T) {
	m := minimal()
	m["CLOUD0_GCP_PROJECTS"] = " a ,, b ,"
	cfg, err := Load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Projects) != 2 || cfg.Projects[0] != "a" || cfg.Projects[1] != "b" {
		t.Fatalf("Projects = %q", cfg.Projects)
	}
	m["CLOUD0_GCP_PROJECTS"] = " , "
	if _, err := Load(env(m)); err == nil {
		t.Fatal("whitespace-only project list accepted")
	}
}

func TestRedacted_NeverExposesTheCredentialsPath(t *testing.T) {
	m := minimal()
	m["GOOGLE_APPLICATION_CREDENTIALS"] = "/very/secret/location/key.json"
	cfg, err := Load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Redacted()
	if r["credentials"] != "set" {
		t.Errorf("credentials = %v, want \"set\"", r["credentials"])
	}
	for k, v := range r {
		if s, ok := v.(string); ok && strings.Contains(s, "secret") {
			t.Errorf("redacted view leaks the credentials path under %q", k)
		}
	}
	delete(m, "GOOGLE_APPLICATION_CREDENTIALS")
	cfg, _ = Load(env(m))
	if cfg.Redacted()["credentials"] != "unset (ADC)" {
		t.Errorf("unset credentials should read \"unset (ADC)\"")
	}
}

func TestLoad_ProposerSettings(t *testing.T) {
	cfg, err := Load(env(minimal()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OpenRouterAPIKey != "" || cfg.LLMModel != "anthropic/claude-sonnet-4-6" {
		t.Errorf("defaults wrong: key set=%v model=%q", cfg.OpenRouterAPIKey != "", cfg.LLMModel)
	}
	if cfg.Redacted()["openrouter_api_key"] != "unset" {
		t.Errorf("unset key should read \"unset\"")
	}

	m := minimal()
	m["CLOUD0_OPENROUTER_API_KEY"] = "  placeholder-not-a-real-key  "
	m["CLOUD0_LLM_MODEL"] = "vendor/model-x"
	cfg, err = Load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OpenRouterAPIKey != "placeholder-not-a-real-key" || cfg.LLMModel != "vendor/model-x" {
		t.Errorf("not read/trimmed: model=%q", cfg.LLMModel)
	}
	r := cfg.Redacted()
	if r["openrouter_api_key"] != "set" || r["llm_model"] != "vendor/model-x" {
		t.Errorf("redacted view wrong: %v", r)
	}
	for k, v := range r {
		if s, ok := v.(string); ok && strings.Contains(s, "placeholder-not-a-real-key") {
			t.Errorf("redacted view leaks the API key under %q", k)
		}
	}
}

func TestLoad_PasswordIsOptionalAndNeverPrinted(t *testing.T) {
	cfg, err := Load(env(minimal()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Password != "" || cfg.Redacted()["password"] != "unset" {
		t.Errorf("unset password: set=%v redacted=%v", cfg.Password != "", cfg.Redacted()["password"])
	}

	m := minimal()
	m["CLOUD0_PASSWORD"] = "  placeholder-password  "
	cfg, err = Load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Password != "placeholder-password" {
		t.Errorf("password not read/trimmed")
	}
	r := cfg.Redacted()
	if r["password"] != "set" {
		t.Errorf("redacted password = %v, want set", r["password"])
	}
	for k, v := range r {
		if s, ok := v.(string); ok && strings.Contains(s, "placeholder-password") {
			t.Errorf("redacted view leaks the password under %q", k)
		}
	}
}

func TestLoad_IaCDefaultsAndMissing(t *testing.T) {
	cfg, err := Load(env(minimal()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.IaCBranch != "main" || cfg.IaCDir != "gcp/{project}" || !cfg.IaCAutomerge || cfg.IaCConfigured() || cfg.JobsConfigured() {
		t.Fatalf("defaults: %+v", cfg)
	}
	if got := strings.Join(cfg.IaCMissing(), ","); got != "CLOUD0_IAC_REPO,CLOUD0_GITHUB_APP_ID,CLOUD0_GITHUB_APP_INSTALLATION_ID,CLOUD0_GITHUB_APP_KEY_FILE" {
		t.Fatalf("missing = %s", got)
	}
	if cfg.IaCProjectDir("proj-a") != "gcp/proj-a" {
		t.Fatalf("dir = %s", cfg.IaCProjectDir("proj-a"))
	}
	if r := cfg.Redacted(); r["iac_writes"] != false || r["github_app_key_file"] != "unset" {
		t.Fatalf("redacted: %v", r)
	}
}

func TestLoad_IaCFullAndPartial(t *testing.T) {
	m := minimal()
	m["CLOUD0_IAC_REPO"] = "acme/infra"
	m["CLOUD0_IAC_BRANCH"] = "release/prod"
	m["CLOUD0_IAC_DIR"] = "/terraform/{project}/"
	m["CLOUD0_IAC_AUTOMERGE"] = "false"
	m["CLOUD0_GITHUB_APP_ID"] = "123"
	m["CLOUD0_GITHUB_APP_INSTALLATION_ID"] = "456"
	m["CLOUD0_GITHUB_APP_KEY_FILE"] = "/secrets/github/key.pem"
	m["CLOUD0_JOBS_AUDIENCE"] = "https://cloud0.example.com/api/jobs/spend-check, https://cloud0.example.com/api/jobs/refresh,"
	m["CLOUD0_JOBS_INVOKERS"] = "scheduler@p.iam.gserviceaccount.com, other@p.iam.gserviceaccount.com"
	cfg, err := Load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.IaCConfigured() || cfg.IaCAutomerge || cfg.GitHubAppID != 123 || cfg.GitHubInstallationID != 456 || cfg.IaCBranch != "release/prod" ||
		cfg.IaCProjectDir("p1") != "terraform/p1" || !cfg.JobsConfigured() || len(cfg.JobsInvokers) != 2 ||
		len(cfg.JobsAudiences) != 2 || cfg.JobsAudiences[1] != "https://cloud0.example.com/api/jobs/refresh" {
		t.Fatalf("cfg: %+v", cfg)
	}
	r := cfg.Redacted()
	if r["github_app_key_file"] != "set" || strings.Contains(fmt.Sprint(r), "/secrets/github/key.pem") {
		t.Fatalf("key file path must not be printed: %v", r)
	}
	delete(m, "CLOUD0_GITHUB_APP_KEY_FILE")
	cfg, err = Load(env(m))
	if err != nil {
		t.Fatalf("a partial set is not an error: %v", err)
	}
	if cfg.IaCConfigured() || strings.Join(cfg.IaCMissing(), ",") != "CLOUD0_GITHUB_APP_KEY_FILE" {
		t.Fatalf("missing = %v", cfg.IaCMissing())
	}
}

func TestLoad_IaCValidation(t *testing.T) {
	for k, v := range map[string]string{
		"CLOUD0_IAC_REPO":                   "not a repo",
		"CLOUD0_IAC_BRANCH":                 "../main",
		"CLOUD0_IAC_DIR":                    "gcp/../etc",
		"CLOUD0_IAC_AUTOMERGE":              "sometimes",
		"CLOUD0_GITHUB_APP_ID":              "abc",
		"CLOUD0_GITHUB_APP_INSTALLATION_ID": "-1",
		"CLOUD0_JOBS_INVOKERS":              "not-an-email",
	} {
		m := minimal()
		m[k] = v
		_, err := Load(env(m))
		var ve *ValidationError
		if !errors.As(err, &ve) || !strings.Contains(err.Error(), k) {
			t.Errorf("%s=%q: err = %v", k, v, err)
		}
	}
}

func TestLoad_PublicURLIsOptionalAndNormalised(t *testing.T) {
	cfg, err := Load(env(minimal()))
	if err != nil || cfg.PublicURL != "" {
		t.Fatalf("unset: %q, %v", cfg.PublicURL, err)
	}
	for in, want := range map[string]string{
		"https://cloud0.example.com":       "https://cloud0.example.com",
		" https://cloud0.example.com/ ":    "https://cloud0.example.com",
		"http://localhost:8087":            "http://localhost:8087",
		"https://tools.example.com/cloud0": "https://tools.example.com/cloud0",
	} {
		m := minimal()
		m["CLOUD0_PUBLIC_URL"] = in
		cfg, err := Load(env(m))
		if err != nil || cfg.PublicURL != want {
			t.Errorf("%q: got %q, %v; want %q", in, cfg.PublicURL, err, want)
		}
		if cfg.Redacted()["public_url"] != want {
			t.Errorf("%q: Redacted public_url = %v", in, cfg.Redacted()["public_url"])
		}
	}
}

func TestLoad_Zer0(t *testing.T) {
	// Unset: Zer0 off, the password alone signs in.
	m := minimal()
	m["CLOUD0_PASSWORD"] = "pw"
	cfg, err := Load(env(m))
	if err != nil || cfg.Zer0IdentityConfigured() || cfg.Zer0WebConfigured() || !cfg.PasswordLogin() || cfg.RequireIdentity {
		t.Fatalf("unset: %+v %v", cfg, err)
	}

	// Issuer + tenant only: MCP identity on, web sign-in unchanged.
	m["CLOUD0_ZER0_ISSUER"] = "https://zer0.example.com/"
	m["CLOUD0_ZER0_TENANT"] = "smalltech"
	m["CLOUD0_REQUIRE_IDENTITY"] = "true"
	cfg, err = Load(env(m))
	if err != nil || !cfg.Zer0IdentityConfigured() || cfg.Zer0WebConfigured() || !cfg.PasswordLogin() || !cfg.RequireIdentity ||
		cfg.Zer0Issuer != "https://zer0.example.com" {
		t.Fatalf("identity only: %+v %v", cfg, err)
	}

	// Full set: web sign-in on, the password off unless CLOUD0_LEGACY_LOGIN=true.
	m["CLOUD0_ZER0_CLIENT_ID"] = "cloud0"
	m["CLOUD0_ZER0_CLIENT_SECRET"] = "very-secret-value"
	m["CLOUD0_PUBLIC_URL"] = "https://cloud0.smalltech.in"
	cfg, err = Load(env(m))
	if err != nil || !cfg.Zer0WebConfigured() || cfg.PasswordLogin() {
		t.Fatalf("web: %+v %v", cfg, err)
	}
	if s := fmt.Sprint(cfg.Redacted()); strings.Contains(s, "very-secret-value") || !strings.Contains(s, "zer0_client_secret:set") {
		t.Fatalf("redacted: %s", s)
	}
	m["CLOUD0_LEGACY_LOGIN"] = "true"
	if cfg, err = Load(env(m)); err != nil || !cfg.PasswordLogin() {
		t.Fatalf("legacy: %v", err)
	}

	bad := []struct {
		name, variable string
		set            map[string]string
	}{
		{"issuer without tenant", "CLOUD0_ZER0_TENANT", map[string]string{"CLOUD0_ZER0_ISSUER": "https://zer0.example.com"}},
		{"tenant without issuer", "CLOUD0_ZER0_ISSUER", map[string]string{"CLOUD0_ZER0_TENANT": "smalltech"}},
		{"http issuer", "CLOUD0_ZER0_ISSUER", map[string]string{"CLOUD0_ZER0_ISSUER": "http://zer0.example.com", "CLOUD0_ZER0_TENANT": "smalltech"}},
		{"bad tenant", "CLOUD0_ZER0_TENANT", map[string]string{"CLOUD0_ZER0_ISSUER": "https://zer0.example.com", "CLOUD0_ZER0_TENANT": "Small Tech"}},
		{"client id without secret", "CLOUD0_ZER0_CLIENT_ID", map[string]string{"CLOUD0_ZER0_ISSUER": "https://z.example.com", "CLOUD0_ZER0_TENANT": "smalltech",
			"CLOUD0_ZER0_CLIENT_ID": "cloud0", "CLOUD0_PUBLIC_URL": "https://c.example.com"}},
		{"web sign-in without public URL", "CLOUD0_PUBLIC_URL", map[string]string{"CLOUD0_ZER0_ISSUER": "https://z.example.com", "CLOUD0_ZER0_TENANT": "smalltech",
			"CLOUD0_ZER0_CLIENT_ID": "cloud0", "CLOUD0_ZER0_CLIENT_SECRET": "s"}},
		{"require identity without issuer", "CLOUD0_REQUIRE_IDENTITY", map[string]string{"CLOUD0_REQUIRE_IDENTITY": "true"}},
		{"require identity not a bool", "CLOUD0_REQUIRE_IDENTITY", map[string]string{"CLOUD0_REQUIRE_IDENTITY": "yes please"}},
		{"legacy login without password", "CLOUD0_LEGACY_LOGIN", map[string]string{"CLOUD0_LEGACY_LOGIN": "true"}},
	}
	for _, tc := range bad {
		m := minimal()
		for k, v := range tc.set {
			m[k] = v
		}
		_, err := Load(env(m))
		var ve *ValidationError
		if err == nil || !errors.As(err, &ve) || !strings.Contains(err.Error(), tc.variable) {
			t.Errorf("%s: err = %v, want one naming %s", tc.name, err, tc.variable)
		}
	}
	// A loopback http issuer is allowed (local Zer0).
	m = minimal()
	m["CLOUD0_ZER0_ISSUER"], m["CLOUD0_ZER0_TENANT"] = "http://127.0.0.1:8090", "smalltech"
	if _, err := Load(env(m)); err != nil {
		t.Errorf("loopback issuer: %v", err)
	}
}
