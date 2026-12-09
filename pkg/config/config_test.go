package config

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
)

func TestUnmarshalCaddyfile(t *testing.T) {
	d := caddyfile.NewTestDispenser(`githost {
		listen :2222
		root /srv/git
		config /srv/config
		access acme-config.git
		secret correct horse battery staple
		hook http://localhost:8080/hook/one
		hook https://localhost:8443/hook/two
	}`)

	var cfg Config
	if err := cfg.UnmarshalCaddyfile(d); err != nil {
		t.Fatal(err)
	}

	if cfg.ListenAddr != ":2222" {
		t.Errorf("listen_addr = %q, want %q", cfg.ListenAddr, ":2222")
	}
	if cfg.RepoRoot.Path != "/srv/git" {
		t.Errorf("repo_root = %q, want %q", cfg.RepoRoot.Path, "/srv/git")
	}
	if cfg.ConfigDir.Path != "/srv/config" {
		t.Errorf("config_dir = %q, want %q", cfg.ConfigDir.Path, "/srv/config")
	}
	if cfg.ConfigRepo != "acme-config.git" {
		t.Errorf("config_repo = %q, want %q", cfg.ConfigRepo, "acme-config.git")
	}
	if cfg.Secret != "correct horse battery staple" {
		t.Errorf("secret = %q", cfg.Secret)
	}
	if len(cfg.Hooks) != 2 || cfg.Hooks[0].URL != "http://localhost:8080/hook/one" || cfg.Hooks[1].URL != "https://localhost:8443/hook/two" {
		t.Errorf("hooks = %#v", cfg.Hooks)
	}
}

func TestUnmarshalCaddyfileRejectsUnknown(t *testing.T) {
	d := caddyfile.NewTestDispenser(`githost {
		users_file /srv/git/users
	}`)

	var cfg Config
	if err := cfg.UnmarshalCaddyfile(d); err == nil {
		t.Fatal("expected error for unknown subdirective")
	}
}

func TestUnmarshalCaddyfileRejectsExtraArgs(t *testing.T) {
	d := caddyfile.NewTestDispenser(`githost unexpected`)

	var cfg Config
	if err := cfg.UnmarshalCaddyfile(d); err == nil {
		t.Fatal("expected error for extra arguments")
	}
}

func TestParseGlobalOption(t *testing.T) {
	d := caddyfile.NewTestDispenser(`githost {
		listen :2222
	}`)

	val, err := parseGlobalOption(d, nil)
	if err != nil {
		t.Fatal(err)
	}

	app, ok := val.(httpcaddyfile.App)
	if !ok {
		t.Fatalf("global option returned %T, want httpcaddyfile.App", val)
	}
	if app.Name != "githost" {
		t.Errorf("app name = %q, want %q", app.Name, "githost")
	}

	var cfg Config
	if err := json.Unmarshal(app.Value, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.ListenAddr != ":2222" {
		t.Errorf("listen_addr = %q, want %q", cfg.ListenAddr, ":2222")
	}
}

func TestValidateRejectsRelativeRepoRoot(t *testing.T) {
	cfg := Config{
		ListenAddr: ":22",
		RepoRoot:   FSPath{Path: "repos"},
		ConfigDir:  FSPath{Path: DefaultConfigDir},
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error for relative repo_root")
	}
}

func TestValidateRejectsBlankSecret(t *testing.T) {
	cfg := Config{
		ListenAddr: ":22",
		RepoRoot:   FSPath{Path: DefaultRepoRoot},
		ConfigDir:  FSPath{Path: DefaultConfigDir},
		ConfigRepo: DefaultConfigRepo,
		Secret:     "   ",
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error for blank secret")
	}
}

func TestValidateConfigRepo(t *testing.T) {
	for _, repo := range []string{"infra/config.git", "../x.git", ".git", "server-access"} {
		cfg := Config{
			ListenAddr: ":22",
			RepoRoot:   FSPath{Path: DefaultRepoRoot},
			ConfigDir:  FSPath{Path: DefaultConfigDir},
			ConfigRepo: repo,
		}
		if err := cfg.Validate(); err == nil {
			t.Errorf("config_repo %q should fail validation", repo)
		}
	}
}

func TestValidateRejectsRelativeConfigDir(t *testing.T) {
	cfg := Config{
		ListenAddr: ":22",
		RepoRoot:   FSPath{Path: DefaultRepoRoot},
		ConfigDir:  FSPath{Path: "config"},
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error for relative config_dir")
	}
}

func TestValidateRejectsInvalidHook(t *testing.T) {
	for _, hook := range []string{"not a url", "ftp://localhost/hook", "http:///hook"} {
		cfg := Config{
			ListenAddr: ":22",
			RepoRoot:   FSPath{Path: DefaultRepoRoot},
			ConfigDir:  FSPath{Path: DefaultConfigDir},
			ConfigRepo: DefaultConfigRepo,
			Hooks:      []Rule{{URL: hook}},
		}
		if err := cfg.Validate(); err == nil {
			t.Errorf("hook %q should fail validation", hook)
		}
	}
}

func TestApplyDefaults(t *testing.T) {
	var cfg Config
	cfg.ApplyDefaults()

	if cfg.ListenAddr != DefaultListenAddr {
		t.Errorf("listen_addr = %q, want %q", cfg.ListenAddr, DefaultListenAddr)
	}
	if cfg.RepoRoot.Path != DefaultRepoRoot {
		t.Errorf("repo_root = %q, want %q", cfg.RepoRoot.Path, DefaultRepoRoot)
	}
	if cfg.ConfigDir.Path != DefaultConfigDir {
		t.Errorf("config_dir = %q, want %q", cfg.ConfigDir.Path, DefaultConfigDir)
	}
	if cfg.ConfigRepo != DefaultConfigRepo {
		t.Errorf("config_repo = %q, want %q", cfg.ConfigRepo, DefaultConfigRepo)
	}
}

func TestUnmarshalCaddyfileBlockForm(t *testing.T) {
	d := caddyfile.NewTestDispenser(`githost {
		hook {
			repos *.git acme/*
			files *
			url http://localhost:18080/hook
		}
		filter {
			repos server-access.git
			files users admins
			url http://localhost:18081/filter
		}
	}`)

	var cfg Config
	if err := cfg.UnmarshalCaddyfile(d); err != nil {
		t.Fatal(err)
	}

	if len(cfg.Hooks) != 1 || cfg.Hooks[0].URL != "http://localhost:18080/hook" {
		t.Fatalf("hooks = %#v", cfg.Hooks)
	}
	if len(cfg.Hooks[0].Repos) != 2 || cfg.Hooks[0].Repos[0] != "*.git" || cfg.Hooks[0].Repos[1] != "acme/*" {
		t.Errorf("hook repos = %#v", cfg.Hooks[0].Repos)
	}
	if len(cfg.Hooks[0].Files) != 1 || cfg.Hooks[0].Files[0] != "*" {
		t.Errorf("hook files = %#v", cfg.Hooks[0].Files)
	}

	if len(cfg.Filters) != 1 || cfg.Filters[0].URL != "http://localhost:18081/filter" {
		t.Fatalf("filters = %#v", cfg.Filters)
	}
	if len(cfg.Filters[0].Repos) != 1 || cfg.Filters[0].Repos[0] != "server-access.git" {
		t.Errorf("filter repos = %#v", cfg.Filters[0].Repos)
	}
	if len(cfg.Filters[0].Files) != 2 || cfg.Filters[0].Files[0] != "users" || cfg.Filters[0].Files[1] != "admins" {
		t.Errorf("filter files = %#v", cfg.Filters[0].Files)
	}
}

func TestUnmarshalCaddyfileSimpleForm(t *testing.T) {
	d := caddyfile.NewTestDispenser(`githost {
		hook http://localhost:18080/hook
		filter http://localhost:18081/filter
	}`)

	var cfg Config
	if err := cfg.UnmarshalCaddyfile(d); err != nil {
		t.Fatal(err)
	}

	if len(cfg.Hooks) != 1 || cfg.Hooks[0].URL != "http://localhost:18080/hook" {
		t.Fatalf("hooks = %#v", cfg.Hooks)
	}
	if len(cfg.Hooks[0].Repos) != 1 || cfg.Hooks[0].Repos[0] != "*" {
		t.Errorf("hook repos default = %#v", cfg.Hooks[0].Repos)
	}
	if len(cfg.Filters) != 1 || cfg.Filters[0].URL != "http://localhost:18081/filter" {
		t.Fatalf("filters = %#v", cfg.Filters)
	}
}

func TestUnmarshalCaddyfileMirrorBlock(t *testing.T) {
	d := caddyfile.NewTestDispenser(`githost {
		mirror git@github.com:acme {
			keyfile /srv/keys/mirror_key
			repos acme/*
			every 5m
			retain 5h
			readonly
		}
	}`)

	var cfg Config
	if err := cfg.UnmarshalCaddyfile(d); err != nil {
		t.Fatal(err)
	}
	cfg.ApplyDefaults()

	if len(cfg.Mirrors) != 1 {
		t.Fatalf("expected 1 mirror, got %d", len(cfg.Mirrors))
	}
	m := cfg.Mirrors[0]
	if m.URL != "git@github.com:acme" {
		t.Errorf("mirror url = %q, want %q", m.URL, "git@github.com:acme")
	}
	if m.Keyfile != "/srv/keys/mirror_key" {
		t.Errorf("mirror keyfile = %q", m.Keyfile)
	}
	if m.Retain != "5h" {
		t.Errorf("mirror retain = %q, want %q", m.Retain, "5h")
	}
	if m.RetainDuration != 5*time.Hour {
		t.Errorf("mirror RetainDuration = %v, want %v", m.RetainDuration, 5*time.Hour)
	}
	if len(m.Repos) != 1 || m.Repos[0] != "acme/*" {
		t.Errorf("mirror repos = %#v", m.Repos)
	}
	if m.Every != "5m" {
		t.Errorf("mirror every = %q, want %q", m.Every, "5m")
	}
	if !m.Readonly {
		t.Errorf("mirror readonly = %v, want true", m.Readonly)
	}
}

func TestUnmarshalCaddyfileMirrorSimpleForm(t *testing.T) {
	d := caddyfile.NewTestDispenser(`githost {
		mirror git@github.com:acme
	}`)

	var cfg Config
	if err := cfg.UnmarshalCaddyfile(d); err != nil {
		t.Fatal(err)
	}

	if len(cfg.Mirrors) != 1 {
		t.Fatalf("expected 1 mirror, got %d", len(cfg.Mirrors))
	}
	m := cfg.Mirrors[0]
	if m.URL != "git@github.com:acme" {
		t.Errorf("mirror url = %q, want %q", m.URL, "git@github.com:acme")
	}
}

func TestApplyDefaultsMirror(t *testing.T) {
	cfg := Config{
		Mirrors: []Mirror{
			{URL: "git@github.com:acme", Every: "1h", Retain: "5h"},
			{URL: "git@gitlab.com:other"},
		},
	}
	cfg.ApplyDefaults()

	if len(cfg.Mirrors) != 2 {
		t.Fatalf("expected 2 mirrors, got %d", len(cfg.Mirrors))
	}
	if cfg.Mirrors[0].PollInterval != time.Hour {
		t.Errorf("mirror PollInterval = %v, want %v", cfg.Mirrors[0].PollInterval, time.Hour)
	}
	if cfg.Mirrors[1].PollInterval != DefaultMirrorPoll {
		t.Errorf("mirror PollInterval default = %v, want %v", cfg.Mirrors[1].PollInterval, DefaultMirrorPoll)
	}
	if cfg.Mirrors[0].RetainDuration != 5*time.Hour {
		t.Errorf("mirror RetainDuration = %v, want %v", cfg.Mirrors[0].RetainDuration, 5*time.Hour)
	}
	if cfg.Mirrors[1].RetainDuration != 0 {
		t.Errorf("mirror RetainDuration default = %v, want 0", cfg.Mirrors[1].RetainDuration)
	}
	if cfg.Mirrors[0].Readonly || cfg.Mirrors[1].Readonly {
		t.Errorf("mirrors should not be read-only by default")
	}
}
