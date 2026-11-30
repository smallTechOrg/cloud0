// Package github is a small GitHub REST client authenticated as a GitHub App
// installation. cloud0 uses it to propose infrastructure-as-code changes as
// pull requests on the infra repository, to track their checks and plan
// comments, and to merge them when the plan is safe.
//
// Only the standard library is used: the App JWT is signed with RS256 from
// the PEM private key, exchanged for an installation token that is cached
// until five minutes before it expires. No token, key or header is ever put
// into an error message.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

const (
	defaultAPIBaseURL = "https://api.github.com"
	defaultUserAgent  = "cloud0"
	apiVersion        = "2022-11-28"
	// maxBody caps every response body read.
	maxBody = 10 << 20
)

// ErrNotFound is matched (errors.Is) by an APIError with status 404.
var ErrNotFound = errors.New("github: not found")

// APIError is a non-2xx GitHub answer. Message is GitHub's "message" field.
type APIError struct {
	Status  int
	Message string
	Path    string
}

func (e *APIError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	return fmt.Sprintf("github: %s: %d %s", e.Path, e.Status, msg)
}

// Is makes errors.Is(err, ErrNotFound) true for 404s.
func (e *APIError) Is(target error) bool {
	return target == ErrNotFound && e.Status == http.StatusNotFound
}

// Config configures a Client.
type Config struct {
	APIBaseURL     string // default "https://api.github.com"
	AppID          int64
	InstallationID int64
	PrivateKeyPEM  []byte // PKCS#1 ("RSA PRIVATE KEY") or PKCS#8 ("PRIVATE KEY")
	Repo           string // "owner/name"
	HTTPClient     *http.Client
	Now            func() time.Time
	UserAgent      string
}

// Client talks to one repository as one App installation. Safe for concurrent use.
type Client struct {
	base   string
	repo   string
	ua     string
	http   *http.Client
	now    func() time.Time
	tokens *tokenSource
}

var repoRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)

// New validates cfg and parses the private key.
func New(cfg Config) (*Client, error) {
	if !repoRe.MatchString(cfg.Repo) {
		return nil, fmt.Errorf("github: repo must be owner/name, got %q", cfg.Repo)
	}
	if cfg.AppID <= 0 || cfg.InstallationID <= 0 {
		return nil, errors.New("github: app id and installation id must be positive")
	}
	key, err := parseKey(cfg.PrivateKeyPEM)
	if err != nil {
		return nil, err
	}
	c := &Client{
		base: strings.TrimRight(cfg.APIBaseURL, "/"),
		repo: cfg.Repo,
		ua:   cfg.UserAgent,
		http: cfg.HTTPClient,
		now:  cfg.Now,
	}
	if c.base == "" {
		c.base = defaultAPIBaseURL
	}
	if c.ua == "" {
		c.ua = defaultUserAgent
	}
	if c.http == nil {
		c.http = &http.Client{Timeout: 30 * time.Second}
	}
	if c.now == nil {
		c.now = time.Now
	}
	c.tokens = &tokenSource{c: c, appID: cfg.AppID, installationID: cfg.InstallationID, key: key}
	return c, nil
}

// LoadKey reads the PEM private key file. Errors never echo its content.
func LoadKey(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			return nil, fmt.Errorf("github: read app key file: %v", pe.Err)
		}
		return nil, errors.New("github: read app key file failed")
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, errors.New("github: app key file is empty")
	}
	return b, nil
}

// Repo is "owner/name".
func (c *Client) Repo() string { return c.repo }

// RepoURL is the repository's web URL.
func (c *Client) RepoURL() string { return "https://github.com/" + c.repo }

// repoPath is "/repos/owner/name" + suffix.
func (c *Client) repoPath(suffix string) string { return "/repos/" + c.repo + suffix }

// escapePath escapes each segment of a slash-separated path, keeping the slashes.
func escapePath(p string) string {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

// do sends an authenticated request; out (if non-nil) receives the JSON body.
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	tok, err := c.tokens.token(ctx)
	if err != nil {
		return err
	}
	return c.send(ctx, method, path, "Bearer "+tok, in, out)
}

// send performs one request with the given Authorization value.
func (c *Client) send(ctx context.Context, method, path, auth string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("github: encode %s: %w", path, err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return fmt.Errorf("github: build request %s: %w", stripQuery(path), err)
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", apiVersion)
	req.Header.Set("User-Agent", c.ua)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("github: %s %s: request failed", method, stripQuery(path))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return fmt.Errorf("github: read %s: %w", stripQuery(path), err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		return &APIError{Status: resp.StatusCode, Message: e.Message, Path: method + " " + stripQuery(path)}
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("github: decode %s: %w", stripQuery(path), err)
		}
	}
	return nil
}

func stripQuery(p string) string {
	if i := strings.IndexByte(p, '?'); i >= 0 {
		return p[:i]
	}
	return p
}
