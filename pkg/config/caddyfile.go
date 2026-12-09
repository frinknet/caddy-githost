package config

import (
	"net/url"
	"strings"

	"github.com/caddyserver/caddy/v2/caddyconfig"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
)

func init() {
	httpcaddyfile.RegisterGlobalOption("githost", parseGlobalOption)
}

func (c *Config) UnmarshalCaddyfile(d *caddyfile.Dispenser) error {
	for d.Next() {
		if d.NextArg() {
			return d.ArgErr()
		}
		for d.NextBlock(0) {
			switch d.Val() {
			case "listen":
				if !d.Args(&c.ListenAddr) {
					return d.ArgErr()
				}
			case "root":
				if err := c.RepoRoot.UnmarshalCaddyfile(d); err != nil {
					return err
				}
			case "config":
				if err := c.ConfigDir.UnmarshalCaddyfile(d); err != nil {
					return err
				}
			case "access":
				if !d.Args(&c.ConfigRepo) {
					return d.ArgErr()
				}
			case "secret":
				args := d.RemainingArgs()
				if len(args) == 0 {
					return d.ArgErr()
				}
				c.Secret = strings.Join(args, " ")
			case "hook", "filter":
				kind := d.Val()
				rule, err := parseRule(d)
				if err != nil {
					return err
				}
				if kind == "hook" {
					c.Hooks = append(c.Hooks, rule)
				} else {
					c.Filters = append(c.Filters, rule)
				}
			case "mirror":
				mirror, err := parseMirror(d)
				if err != nil {
					return err
				}
				c.Mirrors = append(c.Mirrors, mirror)
			default:
				return d.Errf("unrecognized githost subdirective %q", d.Val())
			}
		}
	}
	return nil
}

// parseRule parses either simple form `hook|filter <url>` or block form
// `{ repos ..., files ..., refs ..., handles ..., url ... }`.
func parseRule(d *caddyfile.Dispenser) (Rule, error) {
	kind := d.Val()
	if !d.Next() {
		return Rule{}, d.ArgErr()
	}
	if d.Val() == "{" {
		rule := Rule{Repos: []string{"*"}, Files: []string{"*"}, Refs: []string{"*"}, Handles: []string{"*"}}
		for d.Next() {
			if d.Val() == "}" {
				break
			}
			switch d.Val() {
			case "repos":
				rule.Repos = d.RemainingArgs()
				if len(rule.Repos) == 0 {
					return Rule{}, d.ArgErr()
				}
			case "files":
				rule.Files = d.RemainingArgs()
				if len(rule.Files) == 0 {
					return Rule{}, d.ArgErr()
				}
			case "refs":
				rule.Refs = d.RemainingArgs()
				if len(rule.Refs) == 0 {
					return Rule{}, d.ArgErr()
				}
			case "handles":
				rule.Handles = d.RemainingArgs()
				if len(rule.Handles) == 0 {
					return Rule{}, d.ArgErr()
				}
			case "url":
				args := d.RemainingArgs()
				if len(args) != 1 {
					return Rule{}, d.ArgErr()
				}
				rule.URL = args[0]
			default:
				return Rule{}, d.Errf("unrecognized %s subdirective %q", kind, d.Val())
			}
		}
		if rule.URL == "" {
			return Rule{}, d.Errf("%s block requires a url", kind)
		}
		return rule, nil
	}
	endpoint := d.Val()
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return Rule{}, d.Errf("%s must be an http(s) URL: %q", kind, endpoint)
	}
	return Rule{Repos: []string{"*"}, Files: []string{"*"}, Refs: []string{"*"}, Handles: []string{"*"}, URL: endpoint}, nil
}

// parseMirror parses a mirror block:
//   mirror <url> {
//       key  <private key>
//       repos <glob>...
//       every <duration>
//       read_only <bool>
//   }
// Simple form: mirror <url>
func parseMirror(d *caddyfile.Dispenser) (Mirror, error) {
	m := Mirror{}
	if !d.Next() {
		return m, d.ArgErr()
	}
	m.URL = d.Val()
	// Look at the next token to decide block vs simple form.
	if d.Next() {
		if d.Val() == "{" {
			// block form: fall through to subdirective loop
		} else {
			// simple form: put the token back (it's the closing "}")
			d.Prev()
			return m, nil
		}
	} else {
		return m, nil // simple form, end of file
	}
	for d.Next() {
		if d.Val() == "}" {
			break
		}
		switch d.Val() {
		case "keyfile":
			args := d.RemainingArgs()
			if len(args) != 1 {
				return m, d.ArgErr()
			}
			m.Keyfile = args[0]
		case "repos":
			m.Repos = d.RemainingArgs()
			if len(m.Repos) == 0 {
				return m, d.ArgErr()
			}
		case "every":
			if !d.Args(&m.Every) {
				return m, d.ArgErr()
			}
		case "retain":
			if !d.Args(&m.Retain) {
				return m, d.ArgErr()
			}
		case "readonly":
			m.Readonly = true
		default:
			return m, d.Errf("unrecognized mirror subdirective %q", d.Val())
		}
	}
	return m, nil
}

func parseGlobalOption(d *caddyfile.Dispenser, _ any) (any, error) {
	cfg := new(Config)
	if err := cfg.UnmarshalCaddyfile(d); err != nil {
		return nil, err
	}
	return httpcaddyfile.App{Name: "githost", Value: caddyconfig.JSON(cfg, nil)}, nil
}
