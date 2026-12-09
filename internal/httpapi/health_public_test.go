package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// GET /health (agent standard): {"status","version"}, 200 while the database answers.
func TestPublicHealth_OKWithVersion(t *testing.T) {
	f := newFixture(t, true, time.Now())
	res, m := f.do(t, http.MethodGet, "/health")
	if res.StatusCode != 200 || m["status"] != "ok" || m["version"] != "dev" || len(m) != 2 {
		t.Fatalf("GET /health = %d %v, want 200 {status:ok, version:dev}", res.StatusCode, m)
	}

	f.deps.Config.Version = "3f2c1a9"
	srv := httptest.NewServer(NewHandler(f.deps))
	defer srv.Close()
	r, err := http.Get(srv.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var got PublicHealth
	if err := json.NewDecoder(r.Body).Decode(&got); err != nil || got.Version != "3f2c1a9" || got.Status != "ok" {
		t.Fatalf("GET /health with CLOUD0_VERSION = %+v (%v)", got, err)
	}
}

func TestPublicHealth_ErrorWhenDatabaseDown(t *testing.T) {
	f := newFixture(t, true, time.Now())
	_ = f.store.Close()
	res, m := f.do(t, http.MethodGet, "/health")
	if res.StatusCode != http.StatusServiceUnavailable || m["status"] != "error" || m["version"] != "dev" {
		t.Fatalf("GET /health with the database closed = %d %v, want 503 status error", res.StatusCode, m)
	}
}

// The probe needs no sign-in, while /api/v1/health stays behind it.
func TestPublicHealth_IsPublic(t *testing.T) {
	h := NewHandler(Deps{
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
		UI:     http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }),
	})
	saved := testPrincipal
	testPrincipal = nil
	defer func() { testPrincipal = saved }()
	rec := serve(h, httptest.NewRequest(http.MethodGet, "/health", nil))
	var got PublicHealth
	// No store here: the probe answers, and says the database is not there.
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusServiceUnavailable || got.Status != "error" {
		t.Fatalf("anonymous GET /health = %d %s, want the probe's own answer", rec.Code, rec.Body.String())
	}
	if rec := serve(h, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous GET /api/v1/health = %d, want 401", rec.Code)
	}
}
