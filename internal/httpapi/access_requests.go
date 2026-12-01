package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/smallTechOrg/cloud0/internal/logging"
	"github.com/smallTechOrg/cloud0/internal/store"
)

// Access requests (spec/api.md → Access requests). POST is public (the
// landing page's "Request access" form, exempt from the password gate in
// password.go); GET and PATCH are behind the gate like every other API call.
// Nothing is emailed or notified: the owner reviews requests in the app.

const accessRequestsPath = apiPrefix + "/access-requests"

// Spam limits. A filled honeypot gets a fake success and stores nothing.
const (
	accessRequestMaxBody     = 16 << 10 // bytes
	accessRequestPerIPLimit  = 5        // POSTs per IP per window (in memory, per instance)
	accessRequestPerIPWindow = time.Hour
	accessRequestDailyCap    = 200 // stored requests per rolling 24 h, all senders (counted in the database)
	accessRequestDedupe      = 24 * time.Hour
	accessRequestTrackedIPs  = 10000 // the per-IP map is swept of stale entries beyond this size

	maxAccessName    = 200
	maxAccessEmail   = 254
	maxAccessCompany = 200
	maxAccessRole    = 200
	maxAccessMessage = 2000
	maxAccessUA      = 256

	accessRequestsDefaultLimit = 50
	accessRequestsMaxLimit     = 200
)

// accessRequests holds the in-memory per-IP limiter shared by all requests.
type accessRequests struct {
	deps Deps
	salt []byte

	mu    sync.Mutex
	perIP map[string][]time.Time
}

func newAccessRequests(deps Deps) *accessRequests {
	// The IP-hash salt is derived from the server's own secret (the Zer0
	// client secret) so stored hashes cannot be reversed by trying every IPv4
	// address without it. It needs no new configuration.
	salt := sha256.Sum256([]byte("cloud0 access-request ip salt\x00" + deps.Config.Zer0ClientSecret + "\x00" + deps.Config.BillingExportTable))
	return &accessRequests{deps: deps, salt: salt[:], perIP: map[string][]time.Time{}}
}

func (d Deps) registerAccessRequests(r *router) {
	a := newAccessRequests(d)
	r.handle(http.MethodPost, accessRequestsPath, a.handleCreate)
	r.handle(http.MethodGet, accessRequestsPath, a.handleList)
	r.handle(http.MethodPatch, accessRequestsPath+"/{id}", a.handlePatch)
}

// isPublicAccessRequest reports whether r is the one public API call: the
// landing page's POST.
func isPublicAccessRequest(r *http.Request) bool {
	return r.Method == http.MethodPost && r.URL.Path == accessRequestsPath
}

// clientIP is the last X-Forwarded-For hop: Cloud Run's front end appends the
// address it saw, while earlier hops come from the client and can be forged.
// Without the header it is the connection's remote address.
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		hops := strings.Split(xff, ",")
		if ip := net.ParseIP(strings.TrimSpace(hops[len(hops)-1])); ip != nil {
			return ip.String()
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (a *accessRequests) ipHash(ip string) string {
	h := sha256.New()
	h.Write(a.salt)
	h.Write([]byte(ip))
	return hex.EncodeToString(h.Sum(nil))
}

// allow records one attempt from ip and reports whether it is within the
// per-IP limit.
func (a *accessRequests) allow(ip string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	cutoff := now.Add(-accessRequestPerIPWindow)
	if len(a.perIP) > accessRequestTrackedIPs {
		for k, ts := range a.perIP {
			if len(ts) == 0 || !ts[len(ts)-1].After(cutoff) {
				delete(a.perIP, k)
			}
		}
	}
	kept := a.perIP[ip][:0]
	for _, t := range a.perIP[ip] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= accessRequestPerIPLimit {
		a.perIP[ip] = kept
		return false
	}
	a.perIP[ip] = append(kept, now)
	return true
}

func errRateLimited(msg string, retryAfter time.Duration, w http.ResponseWriter) *APIError {
	w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter/time.Second)))
	e := &APIError{Status: http.StatusTooManyRequests, Code: "rate_limited", Message: msg}
	return e.WithHint("Try again later.")
}

type accessRequestBody struct {
	Name    string  `json:"name"`
	Email   string  `json:"email"`
	Company *string `json:"company"`
	Role    *string `json:"role"`
	Message *string `json:"message"`
	Website *string `json:"website"` // honeypot: hidden on the page, must stay empty
}

// accepted is the only success body: nothing stored is echoed back.
var accepted = map[string]bool{"ok": true}

func (a *accessRequests) handleCreate(w http.ResponseWriter, r *http.Request) *APIError {
	now := a.deps.now()
	ip := clientIP(r)
	if !a.allow(ip, now) {
		return errRateLimited("Too many access requests from your network.", accessRequestPerIPWindow, w)
	}

	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, accessRequestMaxBody))
	dec.DisallowUnknownFields()
	var body accessRequestBody
	if err := dec.Decode(&body); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return &APIError{Status: http.StatusRequestEntityTooLarge, Code: "body_too_large", Message: "The request body is larger than 16 KiB."}
		}
		return ErrInvalidRequest("The request body is not valid JSON for this endpoint.").
			WithHint(`Send {"name": "...", "email": "..."} with optional company, role and message.`)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return ErrInvalidRequest("The request body must contain exactly one JSON object.")
	}
	if body.Website != nil && strings.TrimSpace(*body.Website) != "" {
		writeJSON(w, http.StatusAccepted, accepted)
		return nil
	}

	in, aerr := validateAccessRequest(body)
	if aerr != nil {
		return aerr
	}
	ctx := r.Context()
	since := now.Add(-accessRequestDedupe)
	dup, err := store.AccessRequestExistsSince(ctx, a.deps.Store.DB, in.Email, since)
	if err != nil {
		return ErrInternal(err)
	}
	if dup {
		writeJSON(w, http.StatusAccepted, accepted)
		return nil
	}
	n, err := store.CountAccessRequestsSince(ctx, a.deps.Store.DB, since)
	if err != nil {
		return ErrInternal(err)
	}
	if n >= accessRequestDailyCap {
		return errRateLimited("cloud0 is receiving too many access requests right now.", 24*time.Hour, w)
	}
	in.CreatedAt = now
	in.IPHash = a.ipHash(ip)
	in.UserAgent = truncateRunes(strings.TrimSpace(r.UserAgent()), maxAccessUA)
	created, err := store.InsertAccessRequest(ctx, a.deps.Store.DB, in)
	if err != nil {
		return ErrInternal(err)
	}
	if a.deps.Logger != nil {
		a.deps.Logger.InfoContext(ctx, "access_request.created",
			slog.String("request_id", logging.RequestIDFrom(ctx)),
			slog.Int64("id", created.ID),
			slog.Bool("has_company", in.Company != ""))
	}
	writeJSON(w, http.StatusAccepted, accepted)
	return nil
}

// validateAccessRequest trims every field and checks presence, length and
// shape; the email is lower-cased so the duplicate check ignores case.
func validateAccessRequest(b accessRequestBody) (store.NewAccessRequest, *APIError) {
	opt := func(p *string) string {
		if p == nil {
			return ""
		}
		return strings.TrimSpace(*p)
	}
	in := store.NewAccessRequest{
		Name:    strings.TrimSpace(b.Name),
		Email:   strings.ToLower(strings.TrimSpace(b.Email)),
		Company: opt(b.Company),
		Role:    opt(b.Role),
		Message: opt(b.Message),
	}
	invalid := func(field, msg string) *APIError {
		e := &APIError{Status: http.StatusBadRequest, Code: "invalid_access_request", Message: msg}
		return e.WithHint("Check the " + field + " field and send the form again.")
	}
	fields := []struct {
		name, value string
		max         int
		multiline   bool
	}{
		{"name", in.Name, maxAccessName, false},
		{"email", in.Email, maxAccessEmail, false},
		{"company", in.Company, maxAccessCompany, false},
		{"role", in.Role, maxAccessRole, false},
		{"message", in.Message, maxAccessMessage, true},
	}
	for _, f := range fields {
		if !utf8.ValidString(f.value) {
			return in, invalid(f.name, "The "+f.name+" is not valid text.")
		}
		if n := utf8.RuneCountInString(f.value); n > f.max {
			return in, invalid(f.name, "The "+f.name+" is too long (at most "+strconv.Itoa(f.max)+" characters).")
		}
		for _, c := range f.value {
			if unicode.IsControl(c) && !(f.multiline && (c == '\n' || c == '\r' || c == '\t')) {
				return in, invalid(f.name, "The "+f.name+" contains control characters.")
			}
		}
	}
	if in.Name == "" {
		return in, invalid("name", "Your name is required.")
	}
	if in.Email == "" {
		return in, invalid("email", "Your email is required.")
	}
	if !validEmail(in.Email) {
		return in, invalid("email", "That does not look like an email address.")
	}
	return in, nil
}

// validEmail is a shape check, not a deliverability check: one "@", a
// non-empty local part, a dotted domain and no spaces or brackets.
func validEmail(s string) bool {
	local, domain, ok := strings.Cut(s, "@")
	if !ok || local == "" || domain == "" || strings.Contains(domain, "@") {
		return false
	}
	if strings.ContainsAny(s, " \t<>()[]\\,;:\"") {
		return false
	}
	if !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") || strings.Contains(domain, "..") {
		return false
	}
	return true
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max])
}

type accessRequestsResponse struct {
	AccessRequests []store.AccessRequest             `json:"access_requests"`
	NextBefore     *int64                            `json:"next_before"`
	Counts         map[store.AccessRequestStatus]int `json:"counts"`
}

func (a *accessRequests) handleList(w http.ResponseWriter, r *http.Request) *APIError {
	q := r.URL.Query()
	var status store.AccessRequestStatus
	switch s := q.Get("status"); s {
	case "", "all":
	default:
		status = store.AccessRequestStatus(s)
		if !status.Valid() {
			return ErrInvalidRequest("status must be new, approved, declined or all.")
		}
	}
	limit := accessRequestsDefaultLimit
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > accessRequestsMaxLimit {
			return ErrInvalidRequest("limit must be an integer from 1 to " + strconv.Itoa(accessRequestsMaxLimit) + ".")
		}
		limit = n
	}
	var before int64
	if s := q.Get("before"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 1 {
			return ErrInvalidRequest("before must be a positive request id (next_before of the previous page).")
		}
		before = n
	}
	ctx := r.Context()
	// One extra row tells whether another page follows.
	rows, err := store.ListAccessRequests(ctx, a.deps.Store.DB, status, before, limit+1)
	if err != nil {
		return ErrInternal(err)
	}
	resp := accessRequestsResponse{AccessRequests: rows}
	if len(rows) > limit {
		resp.AccessRequests = rows[:limit]
		next := rows[limit-1].ID
		resp.NextBefore = &next
	}
	if resp.Counts, err = store.AccessRequestCounts(ctx, a.deps.Store.DB); err != nil {
		return ErrInternal(err)
	}
	writeJSON(w, http.StatusOK, resp)
	return nil
}

func (a *accessRequests) handlePatch(w http.ResponseWriter, r *http.Request) *APIError {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		return ErrInvalidRequest("The access request id must be a positive integer.")
	}
	var body struct {
		Status *string `json:"status"`
	}
	if aerr := decodeBody(w, r, &body); aerr != nil {
		return aerr
	}
	if body.Status == nil || !store.AccessRequestStatus(*body.Status).Valid() {
		return ErrInvalidRequest(`Send {"status": "approved"}, "declined" or "new".`)
	}
	updated, err := store.SetAccessRequestStatus(r.Context(), a.deps.Store.DB, id, store.AccessRequestStatus(*body.Status), a.deps.now())
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound("No access request " + strconv.FormatInt(id, 10) + ".")
	}
	if err != nil {
		return ErrInternal(err)
	}
	writeJSON(w, http.StatusOK, updated)
	return nil
}
