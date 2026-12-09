package config

import (
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	DefaultListenAddr = ":22"
	DefaultRepoRoot   = "/var/lib/githost/repos"
	DefaultConfigDir  = "/var/caddy/config"
	DefaultConfigRepo = "server-access.git"
	DefaultMirrorPoll = 5 * time.Minute
)

var configRepoPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.git$`)

type Config struct {
	ListenAddr string `json:"listen,omitempty"`
	RepoRoot   FSPath `json:"root,omitempty"`
	ConfigDir  FSPath `json:"config,omitempty"`
	ConfigRepo string `json:"access,omitempty"`
	Secret     string `json:"secret,omitempty"`
	Hooks      []Rule `json:"hook,omitempty"`
	Filters    []Rule `json:"filter,omitempty"`
	Mirrors    []Mirror `json:"mirror,omitempty"`
}

// Mirror configures an upstream git org to mirror. Missing repos are fetched
// from the upstream on demand and re-fetched on the poll interval.
type Mirror struct {
	URL         string   `json:"url"`          // git@host:org or ssh://git@host/org
	Keyfile     string   `json:"keyfile,omitempty"` // path to a PEM private key file for SSH auth to the upstream
	Repos       []string `json:"repos,omitempty"` // glob patterns matched against repo paths
	Every       string   `json:"every,omitempty"` // poll interval, e.g. "5m", "1h"
	PollInterval time.Duration `json:"-"` // parsed poll interval (set by ApplyDefaults)
	Readonly    bool     `json:"readonly"` // reject local pushes to mirrored repos
	Retain          string        `json:"retain,omitempty"` // delete cached repos after this long of failed fetches
	RetainDuration  time.Duration `json:"-"` // parsed retain (set by ApplyDefaults)
}

// Rule matches repositories and files by glob and sends them to a URL.
// Repos, Files, Refs, and Handles default to ["*"] (match everything) when empty.
type Rule struct {
	Repos   []string `json:"repos,omitempty"`
	Files   []string `json:"files,omitempty"`
	Refs    []string `json:"refs,omitempty"`
	Handles []string `json:"handles,omitempty"`
	URL     string   `json:"url"`
}

func (c *Config) ApplyDefaults() {
	if c.ListenAddr == "" {
		c.ListenAddr = DefaultListenAddr
	}
	if c.RepoRoot.Path == "" {
		c.RepoRoot.Path = DefaultRepoRoot
	}
	if c.ConfigDir.Path == "" {
		c.ConfigDir.Path = DefaultConfigDir
	}
	if c.ConfigRepo == "" {
		c.ConfigRepo = DefaultConfigRepo
	}
	if !strings.HasSuffix(c.ConfigRepo, ".git") {
		c.ConfigRepo += ".git"
	}
	for i := range c.Mirrors {
		m := &c.Mirrors[i]
		if m.Every != "" {
			d, err := time.ParseDuration(m.Every)
			if err == nil {
				m.PollInterval = d
			}
		}
		if m.PollInterval == 0 {
			m.PollInterval = DefaultMirrorPoll
		}
		if m.Retain != "" {
			d, err := time.ParseDuration(m.Retain)
			if err == nil {
				m.RetainDuration = d
			}
		}
	}
}

func (c Config) Validate() error {
	if c.ListenAddr == "" {
		return fmt.Errorf("githost: listen is required")
	}
	if c.RepoRoot.Path == "" {
		return fmt.Errorf("githost: root is required")
	}
	if !filepath.IsAbs(c.RepoRoot.Path) {
		return fmt.Errorf("githost: root must be absolute: %q", c.RepoRoot.Path)
	}
	if c.ConfigDir.Path == "" {
		return fmt.Errorf("githost: config is required")
	}
	if !filepath.IsAbs(c.ConfigDir.Path) {
		return fmt.Errorf("githost: config must be absolute: %q", c.ConfigDir.Path)
	}
	if !configRepoPattern.MatchString(c.ConfigRepo) {
		return fmt.Errorf("githost: access must be a single name ending in .git: %q", c.ConfigRepo)
	}
	if c.Secret != "" && strings.TrimSpace(c.Secret) == "" {
		return fmt.Errorf("githost: secret must not be blank")
	}
	for _, m := range c.Mirrors {
		if m.URL == "" {
			return fmt.Errorf("githost: mirror url is required")
		}
		if m.Every != "" {
			if _, err := time.ParseDuration(m.Every); err != nil {
				return fmt.Errorf("githost: mirror every %q is not a valid duration: %w", m.Every, err)
			}
		}
	}
	for _, hook := range c.Hooks {
		u, err := url.Parse(hook.URL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("githost: hook url must be an http(s) URL: %q", hook.URL)
		}
	}
	for _, filter := range c.Filters {
		u, err := url.Parse(filter.URL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("githost: filter url must be an http(s) URL: %q", filter.URL)
		}
	}
	return nil
}
