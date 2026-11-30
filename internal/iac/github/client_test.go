package github

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAppJWT_SignedAndClaims(t *testing.T) {
	k := rsaKey(t)
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	tok, err := appJWT(k, 42, now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("jwt has %d parts", len(parts))
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&k.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatalf("signature does not verify: %v", err)
	}
	var hdr map[string]string
	b, _ := base64.RawURLEncoding.DecodeString(parts[0])
	_ = json.Unmarshal(b, &hdr)
	if hdr["alg"] != "RS256" || hdr["typ"] != "JWT" {
		t.Errorf("header = %v", hdr)
	}
	var claims map[string]any
	b, _ = base64.RawURLEncoding.DecodeString(parts[1])
	_ = json.Unmarshal(b, &claims)
	if claims["iss"] != "42" || int64(claims["iat"].(float64)) != now.Unix()-60 || int64(claims["exp"].(float64)) != now.Add(9*time.Minute).Unix() {
		t.Errorf("claims = %v", claims)
	}
}

func TestNew_KeyFormatsAndValidation(t *testing.T) {
	k := rsaKey(t)
	for name, p := range map[string][]byte{"pkcs1": pkcs1PEM(k), "pkcs8": pkcs8PEM(t, k)} {
		if _, err := New(Config{AppID: 1, InstallationID: 2, PrivateKeyPEM: p, Repo: "o/r"}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	bad := []Config{
		{AppID: 1, InstallationID: 2, PrivateKeyPEM: pkcs1PEM(k), Repo: "noslash"},
		{AppID: 0, InstallationID: 2, PrivateKeyPEM: pkcs1PEM(k), Repo: "o/r"},
		{AppID: 1, InstallationID: 2, PrivateKeyPEM: []byte("not pem SECRETBYTES"), Repo: "o/r"},
	}
	for i, c := range bad {
		_, err := New(c)
		if err == nil {
			t.Errorf("case %d: want error", i)
		} else if strings.Contains(err.Error(), "SECRETBYTES") {
			t.Errorf("error echoes key material: %v", err)
		}
	}
}

func TestLoadKey(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "k.pem")
	if err := os.WriteFile(p, pkcs1PEM(rsaKey(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := LoadKey(p); err != nil || len(b) == 0 {
		t.Fatalf("LoadKey: %v", err)
	}
	if _, err := LoadKey(filepath.Join(dir, "missing.pem")); err == nil {
		t.Fatal("missing file: want error")
	}
}

func TestInstallationToken_CachedAndRefreshed(t *testing.T) {
	f := newFake(t)
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	f.now = func() time.Time { return now }
	f.onJSON("GET /repos/acme/infra/git/ref/heads/main", 200, map[string]any{"object": map[string]string{"sha": "abc"}})
	c := f.client(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := c.BranchSHA(ctx, "main"); err != nil {
			t.Fatal(err)
		}
	}
	if f.tokens != 1 {
		t.Fatalf("tokens minted = %d, want 1 (cached)", f.tokens)
	}
	reqs := f.apiRequests()
	if reqs[0].Auth != "Bearer ghs_tok1" {
		t.Errorf("auth = %q", reqs[0].Auth)
	}
	now = now.Add(56 * time.Minute) // < 5 min left on a 60 min token
	if _, err := c.BranchSHA(ctx, "main"); err != nil {
		t.Fatal(err)
	}
	if f.tokens != 2 {
		t.Fatalf("tokens minted = %d, want 2 (refreshed near expiry)", f.tokens)
	}
	// The token request itself used the App JWT.
	for _, r := range f.reqs {
		if strings.HasSuffix(r.Path, "/app/installations/7/access_tokens") && !strings.HasPrefix(r.Auth, "Bearer ey") {
			t.Errorf("token request auth = %q", r.Auth)
		}
	}
}

func TestGetFile_FoundMissingDir(t *testing.T) {
	f := newFake(t)
	f.on("GET /repos/acme/infra/contents/gcp/p1/a.tf.json", func(w http.ResponseWriter, r *http.Request, _ map[string]any) {
		if r.URL.Query().Get("ref") != "main" {
			t.Errorf("ref = %q", r.URL.Query().Get("ref"))
		}
		enc := base64.StdEncoding.EncodeToString([]byte(`{"x":1}`))
		writeJSONT(w, 200, map[string]any{"type": "file", "encoding": "base64", "content": enc[:4] + "\n" + enc[4:]})
	})
	f.onJSON("GET /repos/acme/infra/contents/gcp/p1", 200, []map[string]any{
		{"name": "a.tf.json", "path": "gcp/p1/a.tf.json", "type": "file", "sha": "s1"},
		{"name": "sub", "path": "gcp/p1/sub", "type": "dir", "sha": "s2"},
	})
	c := f.client(t)
	ctx := context.Background()
	b, found, err := c.GetFile(ctx, "gcp/p1/a.tf.json", "main")
	if err != nil || !found || string(b) != `{"x":1}` {
		t.Fatalf("GetFile = %q %v %v", b, found, err)
	}
	if _, found, err := c.GetFile(ctx, "gcp/p1/nope.tf.json", "main"); err != nil || found {
		t.Fatalf("missing: found=%v err=%v", found, err)
	}
	if _, _, err := c.GetFile(ctx, "gcp/p1", "main"); err == nil {
		t.Fatal("dir: want error")
	}
	entries, found, err := c.ListDir(ctx, "gcp/p1", "main")
	if err != nil || !found || len(entries) != 2 || entries[1] != (DirEntry{Name: "sub", Path: "gcp/p1/sub", Type: "dir", SHA: "s2"}) {
		t.Fatalf("ListDir = %+v %v %v", entries, found, err)
	}
	if _, found, err := c.ListDir(ctx, "gcp/none", "main"); err != nil || found {
		t.Fatalf("ListDir missing: found=%v err=%v", found, err)
	}
}

func TestCommitToNewBranch_OneCommit(t *testing.T) {
	f := newFake(t)
	f.onJSON("GET /repos/acme/infra/git/ref/heads/main", 200, map[string]any{"object": map[string]string{"sha": "base1"}})
	f.onJSON("GET /repos/acme/infra/git/commits/base1", 200, map[string]any{"tree": map[string]string{"sha": "tree0"}})
	blobs := 0
	f.on("POST /repos/acme/infra/git/blobs", func(w http.ResponseWriter, _ *http.Request, body map[string]any) {
		blobs++
		if body["encoding"] != "base64" {
			t.Errorf("blob encoding = %v", body["encoding"])
		}
		writeJSONT(w, 201, map[string]string{"sha": "blob" + strconv.Itoa(blobs)})
	})
	f.onJSON("POST /repos/acme/infra/git/trees", 201, map[string]string{"sha": "tree1"})
	f.onJSON("POST /repos/acme/infra/git/commits", 201, map[string]string{"sha": "commit1"})
	f.onJSON("POST /repos/acme/infra/git/refs", 201, map[string]any{"ref": "refs/heads/cloud0/x"})
	c := f.client(t)
	sha, err := c.CommitToNewBranch(context.Background(), "main", "cloud0/x-1", "cloud0: change", []FileChange{
		{Path: "gcp/p1/a.tf.json", Content: []byte("{}\n")},
		{Path: "gcp/p1/old.tf.json", Delete: true},
	})
	if err != nil || sha != "commit1" {
		t.Fatalf("commit = %q %v", sha, err)
	}
	var order []string
	for _, r := range f.apiRequests() {
		order = append(order, r.Method+" "+r.Path)
	}
	want := []string{
		"GET /repos/acme/infra/git/ref/heads/main",
		"GET /repos/acme/infra/git/commits/base1",
		"POST /repos/acme/infra/git/blobs",
		"POST /repos/acme/infra/git/trees",
		"POST /repos/acme/infra/git/commits",
		"POST /repos/acme/infra/git/refs",
	}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("order = %v", order)
	}
	reqs := f.apiRequests()
	tree := reqs[3].Body
	if tree["base_tree"] != "tree0" {
		t.Errorf("base_tree = %v", tree["base_tree"])
	}
	entries := tree["tree"].([]any)
	del := entries[1].(map[string]any)
	if v, ok := del["sha"]; !ok || v != nil {
		t.Errorf("delete entry must carry sha: null, got %v", del)
	}
	if entries[0].(map[string]any)["sha"] != "blob1" {
		t.Errorf("write entry = %v", entries[0])
	}
	commit := reqs[4].Body
	if parents := commit["parents"].([]any); len(parents) != 1 || parents[0] != "base1" || commit["tree"] != "tree1" {
		t.Errorf("commit body = %v", commit)
	}
	if ref := reqs[5].Body; ref["ref"] != "refs/heads/cloud0/x-1" || ref["sha"] != "commit1" {
		t.Errorf("ref body = %v", ref)
	}
}

func TestPulls(t *testing.T) {
	f := newFake(t)
	f.on("POST /repos/acme/infra/pulls", func(w http.ResponseWriter, _ *http.Request, body map[string]any) {
		if body["head"] != "cloud0/a" || body["base"] != "main" || body["title"] != "cloud0: t" {
			t.Errorf("create body = %v", body)
		}
		writeJSONT(w, 201, map[string]any{"number": 5, "html_url": "https://github.com/acme/infra/pull/5", "state": "open",
			"head": map[string]any{"ref": "cloud0/a", "sha": "h1"}, "base": map[string]any{"ref": "main"}, "body": nil})
	})
	mk := func(n int, ref, repo string) map[string]any {
		return map[string]any{"number": n, "head": map[string]any{"ref": ref, "sha": "s", "repo": map[string]string{"full_name": repo}}, "base": map[string]any{"ref": "main"}}
	}
	f.on("GET /repos/acme/infra/pulls", func(w http.ResponseWriter, r *http.Request, _ map[string]any) {
		q := r.URL.Query()
		if q.Get("state") != "open" || q.Get("direction") != "desc" {
			t.Errorf("query = %v", q)
		}
		if q.Get("page") == "1" {
			page := []map[string]any{}
			for i := 0; i < 100; i++ {
				ref := "feature/x"
				if i%10 == 0 {
					ref = "cloud0/p" + strconv.Itoa(i)
				}
				page = append(page, mk(1000-i, ref, "acme/infra"))
			}
			page[1] = mk(999, "cloud0/fork", "evil/infra")
			writeJSONT(w, 200, page)
			return
		}
		writeJSONT(w, 200, []map[string]any{mk(7, "cloud0/last", "acme/infra")})
	})
	merged := true
	f.onJSON("GET /repos/acme/infra/pulls/5", 200, map[string]any{"number": 5, "mergeable": merged, "mergeable_state": "clean", "merged": false,
		"head": map[string]any{"ref": "cloud0/a", "sha": "h1"}, "base": map[string]any{"ref": "main"}, "merge_commit_sha": "m0"})
	c := f.client(t)
	ctx := context.Background()
	pr, err := c.CreatePR(ctx, "cloud0: t", "body", "cloud0/a", "main")
	if err != nil || pr.Number != 5 || pr.HeadSHA != "h1" || pr.HTMLURL == "" {
		t.Fatalf("CreatePR = %+v %v", pr, err)
	}
	list, err := c.ListPRs(ctx, "open", "cloud0/", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 11 || list[10].HeadRef != "cloud0/last" {
		t.Fatalf("ListPRs = %d, last %+v", len(list), list[len(list)-1])
	}
	for _, p := range list {
		if p.HeadRef == "cloud0/fork" {
			t.Error("fork PR must be filtered out")
		}
	}
	if l, _ := c.ListPRs(ctx, "open", "cloud0/", 3); len(l) != 3 {
		t.Errorf("limit: got %d", len(l))
	}
	if _, err := c.ListPRs(ctx, "bogus", "cloud0/", 3); err == nil {
		t.Error("bad state: want error")
	}
	got, err := c.GetPR(ctx, 5)
	if err != nil || got.Mergeable == nil || !*got.Mergeable || got.MergeableState != "clean" || got.MergeCommitSHA != "m0" {
		t.Fatalf("GetPR = %+v %v", got, err)
	}
	if _, err := c.GetPR(ctx, 404); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetPR missing: %v", err)
	}
}

func TestChecksStatusComments(t *testing.T) {
	f := newFake(t)
	f.onJSON("GET /repos/acme/infra/commits/h1/check-runs", 200, map[string]any{"total_count": 2, "check_runs": []map[string]any{
		{"name": "terraform", "status": "completed", "conclusion": "success", "html_url": "u1", "completed_at": "2026-11-30T10:00:00Z"},
		{"name": "lint", "status": "in_progress", "conclusion": nil},
	}})
	f.onJSON("GET /repos/acme/infra/commits/h1/status", 200, map[string]any{"state": "pending", "statuses": []map[string]any{{"context": "ci", "state": "pending"}}})
	f.on("GET /repos/acme/infra/issues/5/comments", func(w http.ResponseWriter, r *http.Request, _ map[string]any) {
		if r.URL.Query().Get("page") == "1" {
			page := make([]map[string]any, 100)
			for i := range page {
				page[i] = map[string]any{"id": i + 1, "body": "c", "user": map[string]string{"login": "u", "type": "User"}}
			}
			writeJSONT(w, 200, page)
			return
		}
		writeJSONT(w, 200, []map[string]any{{"id": 101, "body": "### Terraform plan", "user": map[string]string{"login": "github-actions[bot]", "type": "Bot"}}})
	})
	c := f.client(t)
	ctx := context.Background()
	runs, err := c.CheckRuns(ctx, "h1")
	if err != nil || len(runs) != 2 || runs[0].Conclusion != "success" || runs[0].CompletedAt == nil || runs[1].Conclusion != "" || runs[1].Status != "in_progress" {
		t.Fatalf("CheckRuns = %+v %v", runs, err)
	}
	st, err := c.CombinedStatus(ctx, "h1")
	if err != nil || st.State != "pending" || len(st.Statuses) != 1 || st.Statuses[0].Context != "ci" {
		t.Fatalf("CombinedStatus = %+v %v", st, err)
	}
	cs, err := c.IssueComments(ctx, 5)
	if err != nil || len(cs) != 101 || cs[100].User.Type != "Bot" || cs[100].ID != 101 {
		t.Fatalf("IssueComments = %d %v", len(cs), err)
	}
}

func TestMergeAndDeleteBranch(t *testing.T) {
	f := newFake(t)
	f.on("PUT /repos/acme/infra/pulls/5/merge", func(w http.ResponseWriter, _ *http.Request, body map[string]any) {
		if body["merge_method"] != "squash" || body["sha"] != "h1" {
			t.Errorf("merge body = %v", body)
		}
		writeJSONT(w, 200, map[string]any{"sha": "m1", "merged": true, "message": "Pull Request successfully merged"})
	})
	f.onJSON("PUT /repos/acme/infra/pulls/6/merge", 405, map[string]any{"message": "Required status check \"terraform\" is expected."})
	f.on("DELETE /repos/acme/infra/git/refs/heads/cloud0/a-1", func(w http.ResponseWriter, _ *http.Request, _ map[string]any) { w.WriteHeader(204) })
	f.onJSON("DELETE /repos/acme/infra/git/refs/heads/cloud0/gone", 422, map[string]any{"message": "Reference does not exist"})
	f.onJSON("DELETE /repos/acme/infra/git/refs/heads/cloud0/boom", 500, map[string]any{"message": "oops"})
	c := f.client(t)
	ctx := context.Background()
	sha, err := c.MergePR(ctx, 5, "h1", "squash", "cloud0: x")
	if err != nil || sha != "m1" {
		t.Fatalf("MergePR = %q %v", sha, err)
	}
	_, err = c.MergePR(ctx, 6, "h2", "squash", "")
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 405 || !strings.Contains(err.Error(), "Required status check") {
		t.Fatalf("405 merge err = %v", err)
	}
	if strings.Contains(err.Error(), "ghs_") {
		t.Fatalf("error leaks token: %v", err)
	}
	if err := c.DeleteBranch(ctx, "cloud0/a-1"); err != nil {
		t.Errorf("delete: %v", err)
	}
	if err := c.DeleteBranch(ctx, "cloud0/gone"); err != nil {
		t.Errorf("delete gone (422): %v", err)
	}
	if err := c.DeleteBranch(ctx, "cloud0/missing"); err != nil {
		t.Errorf("delete missing (404): %v", err)
	}
	if err := c.DeleteBranch(ctx, "cloud0/boom"); err == nil {
		t.Error("delete 500: want error")
	}
}

func TestEscapePathAndRepoURL(t *testing.T) {
	if got := escapePath("/gcp/my proj/a#b.tf.json/"); got != "gcp/my%20proj/a%23b.tf.json" {
		t.Errorf("escapePath = %q", got)
	}
	k := rsaKey(t)
	c, _ := New(Config{AppID: 1, InstallationID: 2, PrivateKeyPEM: pkcs1PEM(k), Repo: "o/r"})
	if c.RepoURL() != "https://github.com/o/r" || c.Repo() != "o/r" {
		t.Errorf("RepoURL = %q", c.RepoURL())
	}
}
