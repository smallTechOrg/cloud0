package github

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// DirEntry is one item of a directory listing.
type DirEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Type string `json:"type"` // file | dir | symlink | submodule
	SHA  string `json:"sha"`
}

type contentFile struct {
	Type     string `json:"type"`
	Encoding string `json:"encoding"`
	Content  string `json:"content"`
}

func contentsPath(c *Client, path, ref string) string {
	p := c.repoPath("/contents/" + escapePath(path))
	if ref != "" {
		p += "?ref=" + url.QueryEscape(ref)
	}
	return p
}

// GetFile returns a file's content on ref; found is false on 404. A
// directory path is an error.
func (c *Client) GetFile(ctx context.Context, path, ref string) ([]byte, bool, error) {
	var raw any
	if err := c.do(ctx, http.MethodGet, contentsPath(c, path, ref), nil, &raw); err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if _, isDir := raw.([]any); isDir {
		return nil, false, fmt.Errorf("github: %s is a directory, not a file", path)
	}
	m, _ := raw.(map[string]any)
	f := contentFile{}
	f.Type, _ = m["type"].(string)
	f.Encoding, _ = m["encoding"].(string)
	f.Content, _ = m["content"].(string)
	if f.Type != "file" {
		return nil, false, fmt.Errorf("github: %s is a %s, not a file", path, f.Type)
	}
	if f.Encoding != "base64" {
		return nil, false, fmt.Errorf("github: %s has unsupported encoding %q (file too large?)", path, f.Encoding)
	}
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(f.Content, "\n", ""))
	if err != nil {
		return nil, false, fmt.Errorf("github: decode %s: %w", path, err)
	}
	return b, true, nil
}

// ListDir lists a directory on ref; found is false on 404. A file path is an error.
func (c *Client) ListDir(ctx context.Context, path, ref string) ([]DirEntry, bool, error) {
	var raw any
	if err := c.do(ctx, http.MethodGet, contentsPath(c, path, ref), nil, &raw); err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil, false, fmt.Errorf("github: %s is not a directory", path)
	}
	out := make([]DirEntry, 0, len(arr))
	for _, it := range arr {
		m, _ := it.(map[string]any)
		var e DirEntry
		e.Name, _ = m["name"].(string)
		e.Path, _ = m["path"].(string)
		e.Type, _ = m["type"].(string)
		e.SHA, _ = m["sha"].(string)
		out = append(out, e)
	}
	return out, true, nil
}

// BranchSHA is the commit sha at the head of branch.
func (c *Client) BranchSHA(ctx context.Context, branch string) (string, error) {
	var out struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := c.do(ctx, http.MethodGet, c.repoPath("/git/ref/heads/"+escapePath(branch)), nil, &out); err != nil {
		return "", err
	}
	if out.Object.SHA == "" {
		return "", fmt.Errorf("github: branch %s has no sha", branch)
	}
	return out.Object.SHA, nil
}

// FileChange is one file written (Content) or removed (Delete) by a commit.
type FileChange struct {
	Path    string
	Content []byte
	Delete  bool
}

// treeEntry serialises SHA as a pointer so a deletion sends "sha": null.
type treeEntry struct {
	Path string  `json:"path"`
	Mode string  `json:"mode"`
	Type string  `json:"type"`
	SHA  *string `json:"sha"`
}

// CommitToNewBranch creates branch from base's HEAD with exactly one commit
// holding every change (Git Data API: blobs → tree on base_tree → commit →
// ref). It returns the new commit sha.
func (c *Client) CommitToNewBranch(ctx context.Context, base, branch, message string, changes []FileChange) (string, error) {
	if len(changes) == 0 {
		return "", errors.New("github: commit needs at least one change")
	}
	if branch == "" || message == "" {
		return "", errors.New("github: commit needs a branch and a message")
	}
	baseSHA, err := c.BranchSHA(ctx, base)
	if err != nil {
		return "", err
	}
	var baseCommit struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := c.do(ctx, http.MethodGet, c.repoPath("/git/commits/"+url.PathEscape(baseSHA)), nil, &baseCommit); err != nil {
		return "", err
	}
	entries := make([]treeEntry, 0, len(changes))
	for _, ch := range changes {
		p := strings.Trim(ch.Path, "/")
		if p == "" || strings.Contains(p, "..") {
			return "", fmt.Errorf("github: invalid path %q", ch.Path)
		}
		e := treeEntry{Path: p, Mode: "100644", Type: "blob"}
		if !ch.Delete {
			var blob struct {
				SHA string `json:"sha"`
			}
			in := map[string]string{"content": base64.StdEncoding.EncodeToString(ch.Content), "encoding": "base64"}
			if err := c.do(ctx, http.MethodPost, c.repoPath("/git/blobs"), in, &blob); err != nil {
				return "", err
			}
			sha := blob.SHA
			e.SHA = &sha
		}
		entries = append(entries, e)
	}
	var tree struct {
		SHA string `json:"sha"`
	}
	if err := c.do(ctx, http.MethodPost, c.repoPath("/git/trees"), map[string]any{"base_tree": baseCommit.Tree.SHA, "tree": entries}, &tree); err != nil {
		return "", err
	}
	var commit struct {
		SHA string `json:"sha"`
	}
	in := map[string]any{"message": message, "tree": tree.SHA, "parents": []string{baseSHA}}
	if err := c.do(ctx, http.MethodPost, c.repoPath("/git/commits"), in, &commit); err != nil {
		return "", err
	}
	if err := c.do(ctx, http.MethodPost, c.repoPath("/git/refs"), map[string]string{"ref": "refs/heads/" + branch, "sha": commit.SHA}, nil); err != nil {
		return "", err
	}
	return commit.SHA, nil
}

// DeleteBranch removes refs/heads/<branch>; an already-missing branch is not an error.
func (c *Client) DeleteBranch(ctx context.Context, branch string) error {
	err := c.do(ctx, http.MethodDelete, c.repoPath("/git/refs/heads/"+escapePath(branch)), nil, nil)
	var ae *APIError
	if errors.As(err, &ae) && (ae.Status == http.StatusNotFound || ae.Status == http.StatusUnprocessableEntity) {
		return nil
	}
	return err
}
