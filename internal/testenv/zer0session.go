package testenv

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Zer0SessionCookie is the name of cloud0's sign-in session cookie.
const Zer0SessionCookie = "cloud0_user"

// Zer0Session mints the value of a cloud0_user session cookie, as cloud0
// issues it after "Sign in with Google" through Zer0, for a server whose
// CLOUD0_ZER0_CLIENT_SECRET is clientSecret and CLOUD0_ZER0_TENANT is tenant.
// Tests that run the real binary use it to sign in without a real Zer0.
// The format mirrors internal/httpapi (auth_zer0.go: seal), which tests that
// the two agree.
func Zer0Session(clientSecret, tenant, role string, now time.Time) string {
	key := sha256.Sum256([]byte("cloud0 zer0 session key\x00" + clientSecret))
	b, _ := json.Marshal(map[string]any{"sub": "u_test", "email": "test@example.com", "name": "Test",
		"tenant": tenant, "role": role, "exp": now.Add(time.Hour).Unix()})
	payload := base64.RawURLEncoding.EncodeToString(b)
	m := hmac.New(sha256.New, key[:])
	m.Write([]byte("cloud0-user|" + payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// The throwaway Zer0 settings tests start the real binary with: serve refuses
// to start without Zer0, and no Zer0 is contacted (nobody goes through
// "Sign in with Google"; SignedInClient carries a minted session instead).
const (
	testZer0Secret = "local-test-client-secret"
	testZer0Tenant = "localtest"
)

// Zer0EnvNames are the variables Zer0ServeEnv sets; drop inherited copies.
var Zer0EnvNames = []string{"CLOUD0_PUBLIC_URL", "CLOUD0_ZER0_ISSUER", "CLOUD0_ZER0_TENANT", "CLOUD0_ZER0_CLIENT_ID", "CLOUD0_ZER0_CLIENT_SECRET"}

// Zer0ServeEnv is the throwaway Zer0 configuration for a server on port.
func Zer0ServeEnv(port int) []string {
	return []string{
		"CLOUD0_PUBLIC_URL=http://127.0.0.1:" + strconv.Itoa(port),
		"CLOUD0_ZER0_ISSUER=https://zer0.invalid",
		"CLOUD0_ZER0_TENANT=" + testZer0Tenant,
		"CLOUD0_ZER0_CLIENT_ID=cloud0",
		"CLOUD0_ZER0_CLIENT_SECRET=" + testZer0Secret,
	}
}

// SignedInClient is an HTTP client whose /api/ requests carry an admin
// session for a server started with Zer0ServeEnv; pages are fetched signed
// out (a signed-in browser opening / is sent to /app).
func SignedInClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: signedIn{Zer0Session(testZer0Secret, testZer0Tenant, "admin", time.Now())}}
}

type signedIn struct{ session string }

func (s signedIn) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		r = r.Clone(r.Context())
		r.AddCookie(&http.Cookie{Name: Zer0SessionCookie, Value: s.session})
	}
	return http.DefaultTransport.RoundTrip(r)
}
