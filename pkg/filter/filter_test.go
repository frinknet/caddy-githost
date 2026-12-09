package filter

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/frinknet/caddy-githost/pkg/config"
	"go.uber.org/zap"
)

func TestMatch(t *testing.T) {
	rules := []config.Rule{
		{Repos: []string{"*.git"}, Files: []string{"*.secret"}, Refs: []string{"refs/heads/dev"}, Handles: []string{"@bob"}, URL: "http://localhost:18081/check"},
		{Repos: []string{"server-access.git"}, Files: []string{"users"}, Refs: []string{"refs/heads/main"}, Handles: []string{"@alice"}, URL: "http://localhost:18081/lint"},
		{Repos: []string{"acme/*"}, Files: []string{"*"}, Refs: []string{"refs/heads/main"}, Handles: []string{"@alice"}, URL: "http://localhost:18081/all"},
		{Repos: []string{"*.git"}, Files: []string{"README"}, Refs: []string{"refs/heads/main"}, Handles: []string{"@bob"}, URL: "http://localhost:18081/main-only"},
		{Repos: []string{"*.git"}, Files: []string{"README"}, Refs: []string{"refs/heads/main"}, Handles: []string{"@alice"}, URL: "http://localhost:18081/alice-only"},
	}

	// Exact match
	got := Match(rules, "acme/app.git", "users", "refs/heads/main", "@alice")
	if len(got) != 1 || got[0].URL != "http://localhost:18081/all" {
		t.Errorf("acme/app.git/users/main/@alice matched %d rules, want 1 (all)", len(got))
	}

	// glob repo match + glob file match
	got = Match(rules, "acme/site.git", "config.secret", "refs/heads/dev", "@bob")
	if len(got) != 1 || got[0].URL != "http://localhost:18081/check" {
		t.Errorf("acme/site.git/config.secret/dev/@bob matched %d rules, want 1 (check)", len(got))
	}

	// server-access.git/users matches lint
	got = Match(rules, "server-access.git", "users", "refs/heads/main", "@alice")
	if len(got) != 1 || got[0].URL != "http://localhost:18081/lint" {
		t.Errorf("server-access.git/users matched %d rules, want 1 (lint)", len(got))
	}

	// No match (wrong handle)
	got = Match(rules, "acme/app.git", "users", "refs/heads/main", "@mallory")
	if len(got) != 0 {
		t.Errorf("acme/app.git/users/main/@mallory matched %d rules, want 0", len(got))
	}

	// Ref filter: main-only should match refs/heads/main
	got = Match(rules, "app.git", "README", "refs/heads/main", "@bob")
	if len(got) != 1 || got[0].URL != "http://localhost:18081/main-only" {
		t.Errorf("app.git/README/main/@bob matched %d rules, want 1 (main-only)", len(got))
	}

	// Ref filter: dev should not match main-only
	got = Match(rules, "app.git", "README", "refs/heads/dev", "@bob")
	if len(got) != 0 {
		t.Errorf("app.git/README/dev/@bob matched %d rules, want 0", len(got))
	}

	// Handle filter: alice-only should match @alice
	got = Match(rules, "app.git", "README", "refs/heads/main", "@alice")
	if len(got) != 1 || got[0].URL != "http://localhost:18081/alice-only" {
		t.Errorf("app.git/README/main/@alice matched %d rules, want 1 (alice-only)", len(got))
	}

	// Empty lists match everything
	rules = []config.Rule{{URL: "http://localhost:18081/catchall"}}
	got = Match(rules, "anything.git", "anything", "refs/heads/anything", "@anyone")
	if len(got) != 1 || got[0].URL != "http://localhost:18081/catchall" {
		t.Errorf("empty rules should match everything, got %d", len(got))
	}
}

func TestCheckBatch200Passes(t *testing.T) {
	var mu sync.Mutex
	var calls int
	var received []FileChange
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		_ = json.NewDecoder(r.Body).Decode(&received)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	rules := []config.Rule{{Repos: []string{"*"}, Files: []string{"*"}, URL: srv.URL}}
	changes := []FileChange{
		{Repo: "acme/app.git", File: "README", Ref: "refs/heads/main", Handle: "@alice", Content: "hello"},
		{Repo: "acme/app.git", File: "users", Ref: "refs/heads/main", Handle: "@alice", Content: "@bob guest\n"},
	}
	err := Check(context.Background(), zap.NewNop(), rules, changes)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected 1 call, got %d", calls)
	}
	if len(received) != 2 {
		t.Fatalf("expected 2 changes in batch, got %d", len(received))
	}
}

func TestCheckNon200Blocks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("rejected: bad content"))
	}))
	defer srv.Close()

	rules := []config.Rule{{Repos: []string{"*"}, Files: []string{"*"}, URL: srv.URL}}
	changes := []FileChange{
		{Repo: "acme/app.git", File: "README", Ref: "refs/heads/main", Handle: "@alice", Content: "bad"},
	}
	err := Check(context.Background(), zap.NewNop(), rules, changes)
	if err == nil {
		t.Fatal("expected error for non-200 response")
	}
}

func TestCheckEmptyChangesNoOp(t *testing.T) {
	rules := []config.Rule{{Repos: []string{"*"}, Files: []string{"*"}, URL: "http://localhost:18081/noop"}}
	// Should not make any HTTP call or error
	if err := Check(context.Background(), zap.NewNop(), rules, nil); err != nil {
		t.Fatalf("unexpected error for empty changes: %v", err)
	}
}

func TestNotifyBatchNeverReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	rules := []config.Rule{{Repos: []string{"*"}, Files: []string{"*"}, URL: srv.URL}}
	changes := []FileChange{
		{Repo: "acme/app.git", File: "README", Ref: "refs/heads/main", Handle: "@alice", Content: "hello"},
	}
	// Should not panic or return error
	Notify(context.Background(), zap.NewNop(), rules, changes)
}

func TestCheckQueryParams(t *testing.T) {
	// Batch mode uses JSON body, not query params. Verify body content.
	var received []FileChange
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&received)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	rules := []config.Rule{{Repos: []string{"*"}, Files: []string{"*"}, URL: srv.URL}}
	changes := []FileChange{
		{Repo: "acme/app.git", File: "users", Ref: "refs/heads/main", Handle: "@alice", Content: "hello"},
	}
	if err := Check(context.Background(), zap.NewNop(), rules, changes); err != nil {
		t.Fatal(err)
	}
	if len(received) != 1 {
		t.Fatalf("expected 1 change, got %d", len(received))
	}
	if received[0].Repo != "acme/app.git" || received[0].File != "users" || received[0].Ref != "refs/heads/main" || received[0].Handle != "@alice" {
		t.Errorf("bad change: %+v", received[0])
	}
}
