package github

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRequest is one request the fake GitHub received.
type fakeRequest struct {
	Method, Path, Query, Auth string
	Body                      map[string]any
}

// fakeGitHub is an httptest GitHub: the token endpoint answers by itself;
// every other request goes to the routes map ("METHOD /path" → handler).
type fakeGitHub struct {
	t      *testing.T
	srv    *httptest.Server
	mu     sync.Mutex
	reqs   []fakeRequest
	tokens int
	tokTTL time.Duration
	now    func() time.Time
	routes map[string]func(w http.ResponseWriter, r *http.Request, body map[string]any)
}

func newFake(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{t: t, tokTTL: time.Hour, routes: map[string]func(http.ResponseWriter, *http.Request, map[string]any){}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGitHub) on(key string, h func(w http.ResponseWriter, r *http.Request, body map[string]any)) {
	f.routes[key] = h
}

func (f *fakeGitHub) onJSON(key string, status int, v any) {
	f.on(key, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) { writeJSONT(w, status, v) })
}

func writeJSONT(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if b, _ := io.ReadAll(r.Body); len(b) > 0 {
		if err := json.Unmarshal(b, &body); err != nil {
			f.t.Errorf("request body is not JSON: %v", err)
		}
	}
	if r.Header.Get("X-GitHub-Api-Version") != apiVersion || r.Header.Get("Accept") != "application/vnd.github+json" || r.Header.Get("User-Agent") == "" {
		f.t.Errorf("missing GitHub headers on %s %s", r.Method, r.URL.Path)
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, fakeRequest{Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.RawQuery, Auth: r.Header.Get("Authorization"), Body: body})
	f.mu.Unlock()
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens") {
		f.mu.Lock()
		f.tokens++
		n := f.tokens
		f.mu.Unlock()
		now := time.Now()
		if f.now != nil {
			now = f.now()
		}
		writeJSONT(w, http.StatusCreated, map[string]any{"token": "ghs_tok" + string(rune('0'+n)), "expires_at": now.Add(f.tokTTL).UTC().Format(time.RFC3339)})
		return
	}
	h, ok := f.routes[r.Method+" "+r.URL.EscapedPath()]
	if !ok {
		writeJSONT(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	h(w, r, body)
}

// apiRequests are the received requests minus token exchanges.
func (f *fakeGitHub) apiRequests() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeRequest
	for _, r := range f.reqs {
		if !strings.HasSuffix(r.Path, "/access_tokens") {
			out = append(out, r)
		}
	}
	return out
}

var (
	testKeyOnce sync.Once
	testKey     *rsa.PrivateKey
)

func rsaKey(t *testing.T) *rsa.PrivateKey {
	testKeyOnce.Do(func() {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatalf("generate key: %v", err)
		}
		testKey = k
	})
	return testKey
}

func pkcs1PEM(k *rsa.PrivateKey) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
}

func pkcs8PEM(t *testing.T, k *rsa.PrivateKey) []byte {
	b, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: b})
}

func (f *fakeGitHub) client(t *testing.T) *Client {
	c, err := New(Config{APIBaseURL: f.srv.URL, AppID: 42, InstallationID: 7, PrivateKeyPEM: pkcs1PEM(rsaKey(t)), Repo: "acme/infra", Now: f.now})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}
