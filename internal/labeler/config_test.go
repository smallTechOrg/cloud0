package labeler

import (
	"context"
	"strings"
	"testing"
)

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestConfigFromEnv_ImpersonationWinsOverKeyFile(t *testing.T) {
	cfg, err := ConfigFromEnv(envOf(map[string]string{
		EnvImpersonate: " cloud0-labels@my-project.iam.gserviceaccount.com ",
		EnvCredentials: "/secrets/labels/key.json",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Mode != AuthImpersonate || cfg.Impersonate != "cloud0-labels@my-project.iam.gserviceaccount.com" || cfg.KeyPath != "" {
		t.Fatalf("got %+v, want impersonation of cloud0-labels and no key path", cfg)
	}
}

func TestConfigFromEnv_KeyFileForLocalDev(t *testing.T) {
	cfg, err := ConfigFromEnv(envOf(map[string]string{EnvCredentials: "/tmp/key.json"}))
	if err != nil || cfg.Mode != AuthKeyFile || cfg.KeyPath != "/tmp/key.json" {
		t.Fatalf("got %+v, %v", cfg, err)
	}
}

func TestConfigFromEnv_NoneWhenUnset(t *testing.T) {
	cfg, err := ConfigFromEnv(envOf(nil))
	if err != nil || cfg.Mode != AuthNone {
		t.Fatalf("got %+v, %v", cfg, err)
	}
	if _, err := New(context.Background(), cfg); err == nil {
		t.Fatal("New with AuthNone must fail")
	}
}

func TestConfigFromEnv_RejectsNonServiceAccount(t *testing.T) {
	for _, v := range []string{
		"cloud0-labels",               // bare id
		"someone@example.com",         // a user, not a service account
		"x@p.iam.gserviceaccount.com", // id too short
		"cloud0-labels@evil.com/.gserviceaccount.com",
		"cloud0-labels@p.iam.gserviceaccount.com\nx@q.iam.gserviceaccount.com",
		`{"type":"service_account","private_key":"PRIVATE-KEY-PLACEHOLDER"}`, // a key pasted by mistake
	} {
		_, err := ConfigFromEnv(envOf(map[string]string{EnvImpersonate: v, EnvCredentials: "/k.json"}))
		if err == nil {
			t.Errorf("%q: want error", v)
			continue
		}
		// The error names the variable but never echoes the value (it could be a pasted key).
		if strings.Contains(err.Error(), "PRIVATE-KEY") || !strings.Contains(err.Error(), EnvImpersonate) {
			t.Errorf("%q: unexpected error %q", v, err)
		}
	}
}

func TestConfigFromEnv_AcceptsGoogleManagedAccounts(t *testing.T) {
	for _, v := range []string{
		"cloud0-labels@ai-agent-boilerplate0.iam.gserviceaccount.com",
		"my-project@appspot.gserviceaccount.com",
		"123456789012-compute@developer.gserviceaccount.com",
	} {
		if cfg, err := ConfigFromEnv(envOf(map[string]string{EnvImpersonate: v})); err != nil || cfg.Mode != AuthImpersonate {
			t.Errorf("%q: got %+v, %v", v, cfg, err)
		}
	}
}
