package filter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/frinknet/caddy-githost/pkg/config"
	"go.uber.org/zap"
)

var client = &http.Client{Timeout: 10 * time.Second}

// FileChange describes one proposed file modification in a push.
type FileChange struct {
	Repo   string `json:"repo"`
	File   string `json:"file"`
	Ref    string `json:"ref"`
	Handle string `json:"handle"`
	// Content is the proposed file content as a string. Empty when Diff is set.
	Content string `json:"content,omitempty"`
	// Diff is the git diff for the file when Content is empty.
	Diff string `json:"diff,omitempty"`
}

// Match returns the rules that apply to the given repo, file path, ref, and handle.
// A rule matches when the repo matches any Repos glob, the path matches any Files glob,
// the ref matches any Refs glob, and the handle matches any Handles glob.
// Empty lists match everything.
func Match(rules []config.Rule, repo, path, ref, handle string) []config.Rule {
	matched := make([]config.Rule, 0, len(rules))
	for _, rule := range rules {
		if !globAny(rule.Repos, repo) {
			continue
		}
		if !globAny(rule.Files, path) {
			continue
		}
		if !globAny(rule.Refs, ref) {
			continue
		}
		if !globAny(rule.Handles, handle) {
			continue
		}
		matched = append(matched, rule)
	}
	return matched
}

func globAny(patterns []string, s string) bool {
	if len(patterns) == 0 {
		return true
	}
	for _, p := range patterns {
		if p == "*" {
			return true
		}
		if ok, _ := globMatch(p, s); ok {
			return true
		}
	}
	return false
}

// globMatch reports whether s matches the glob pattern p. Unlike path.Match,
// '*' matches any characters including '/', so "*.git" matches "acme/app.git".
func globMatch(pattern, s string) (bool, error) {
	var buf strings.Builder
	buf.WriteString("^")
	for _, c := range pattern {
		switch c {
		case '*':
			buf.WriteString(".*")
		case '?':
			buf.WriteString(".")
		case '.', '+', '(', ')', '|', '[', ']', '{', '}', '^', '$', '\\':
			buf.WriteString("\\")
			buf.WriteRune(c)
		default:
			buf.WriteRune(c)
		}
	}
	buf.WriteString("$")
	return regexp.MatchString(buf.String(), s)
}

// Check posts all file changes to every matching rule's endpoint in a single
// batch per endpoint. If any endpoint returns a non-2xx status or the request
// fails, the push is rejected and the first error is returned.
func Check(ctx context.Context, logger *zap.Logger, rules []config.Rule, changes []FileChange) error {
	if logger == nil {
		logger = zap.NewNop()
	}
	if len(changes) == 0 {
		return nil
	}
	// Group changes by endpoint: each rule that matches any change gets
	// all matching changes in one POST.
	type endpointChanges struct {
		url     string
		changes []FileChange
	}
	var endpoints []endpointChanges
	seen := make(map[string]int)
	for _, change := range changes {
		for _, rule := range Match(rules, change.Repo, change.File, change.Ref, change.Handle) {
			if i, ok := seen[rule.URL]; ok {
				endpoints[i].changes = append(endpoints[i].changes, change)
			} else {
				seen[rule.URL] = len(endpoints)
				endpoints = append(endpoints, endpointChanges{url: rule.URL, changes: []FileChange{change}})
			}
		}
	}
	for _, ep := range endpoints {
		if err := postBatch(ctx, logger, ep.url, ep.changes); err != nil {
			return err
		}
	}
	return nil
}

// Notify posts all file changes to every matching rule's endpoint in a single
// batch per endpoint but never returns an error: failures are logged only.
// Used for best-effort hooks.
func Notify(ctx context.Context, logger *zap.Logger, rules []config.Rule, changes []FileChange) {
	if logger == nil {
		logger = zap.NewNop()
	}
	if len(changes) == 0 {
		return
	}
	type endpointChanges struct {
		url     string
		changes []FileChange
	}
	var endpoints []endpointChanges
	seen := make(map[string]int)
	for _, change := range changes {
		for _, rule := range Match(rules, change.Repo, change.File, change.Ref, change.Handle) {
			if i, ok := seen[rule.URL]; ok {
				endpoints[i].changes = append(endpoints[i].changes, change)
			} else {
				seen[rule.URL] = len(endpoints)
				endpoints = append(endpoints, endpointChanges{url: rule.URL, changes: []FileChange{change}})
			}
		}
	}
	for _, ep := range endpoints {
		if err := postBatch(ctx, logger, ep.url, ep.changes); err != nil {
			logger.Error("hook request failed", zap.String("hook", ep.url), zap.Error(err))
		}
	}
}

func postBatch(ctx context.Context, logger *zap.Logger, endpoint string, changes []FileChange) error {
	body, err := json.Marshal(changes)
	if err != nil {
		return err
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		b, _ := io.ReadAll(resp.Body)
		return errors.New("filter " + endpoint + " returned " + resp.Status + ": " + strings.TrimSpace(string(b)))
	}
	return nil
}
