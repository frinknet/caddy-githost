package config

import (
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	DefaultListenAddr = ":22"
	DefaultRepoRoot   = "/var/lib/githost/repos"
	DefaultConfigDir  = "/var/caddy/config"
	DefaultConfigRepo = "server-access.git"
)

var configRepoPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.git$`)

type Config struct {
	ListenAddr string   `json:"listen_addr,omitempty"`
	RepoRoot   FSPath   `json:"repo_root,omitempty"`
	ConfigDir  FSPath   `json:"config_dir,omitempty"`
	ConfigRepo string   `json:"config_repo,omitempty"`
	Secret     string   `json:"secret,omitempty"`
	Hooks      []string `json:"hook,omitempty"`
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
}

func (c Config) Validate() error {
	if c.ListenAddr == "" {
		return fmt.Errorf("githost: listen_addr is required")
	}
	if c.RepoRoot.Path == "" {
		return fmt.Errorf("githost: repo_root is required")
	}
	if !filepath.IsAbs(c.RepoRoot.Path) {
		return fmt.Errorf("githost: repo_root must be absolute: %q", c.RepoRoot.Path)
	}
	if c.ConfigDir.Path == "" {
		return fmt.Errorf("githost: config_dir is required")
	}
	if !filepath.IsAbs(c.ConfigDir.Path) {
		return fmt.Errorf("githost: config_dir must be absolute: %q", c.ConfigDir.Path)
	}
	if !configRepoPattern.MatchString(c.ConfigRepo) {
		return fmt.Errorf("githost: config_repo must be a single name ending in .git: %q", c.ConfigRepo)
	}
	if c.Secret != "" && strings.TrimSpace(c.Secret) == "" {
		return fmt.Errorf("githost: secret must not be blank")
	}
	for _, hook := range c.Hooks {
		u, err := url.Parse(hook)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("githost: hook must be an http(s) URL: %q", hook)
		}
	}
	return nil
}
