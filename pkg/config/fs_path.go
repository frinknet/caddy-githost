package config

import (
	"encoding/json"
	"strings"

	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
)

// FSPath represents a filesystem path with an optional Caddy filesystem
// namespace prefix. The format is "<fsname>:path" where fsname references a
// Caddy filesystem registered under caddy.fs.<name>. An unprefixed path uses
// the default filesystem (local OS).
type FSPath struct {
	FSName string `json:"fs_name,omitempty"`
	Path   string `json:"path,omitempty"`
}

// ParseFSPath splits a string of the form "<fsname>:path" into its components.
// If no "fsname:" prefix is present, fsName is empty and the whole string is
// the path (using the default filesystem).
func ParseFSPath(s string) (fsName, path string) {
	// Only split on the first "://" or ":" that looks like a scheme prefix.
	// A Windows path like "C:\..." should not be treated as an fsname prefix.
	if idx := strings.Index(s, "://"); idx >= 0 {
		return s[:idx], s[idx+3:]
	}
	if idx := strings.Index(s, ":"); idx >= 0 {
		// Heuristic: a single-letter prefix before ":" is likely a Windows
		// drive letter, not an fsname. Multi-letter prefixes are treated as
		// fsnames.
		prefix := s[:idx]
		if len(prefix) == 1 {
			return "", s
		}
		return prefix, s[idx+1:]
	}
	return "", s
}

// String returns the FSPath in "<fsname>:path" format, or just the path if
// fsName is empty.
func (f FSPath) String() string {
	if f.FSName == "" {
		return f.Path
	}
	return f.FSName + ":" + f.Path
}

// UnmarshalCaddyfile parses a Caddyfile argument of the form "<fsname>:path"
// or just "path".
func (f *FSPath) UnmarshalCaddyfile(d *caddyfile.Dispenser) error {
	if !d.NextArg() {
		return d.ArgErr()
	}
	fsName, path := ParseFSPath(d.Val())
	f.FSName = fsName
	f.Path = path
	return nil
}

// MarshalJSON implements json.Marshaler.
func (f FSPath) MarshalJSON() ([]byte, error) {
	if f.FSName == "" {
		return []byte(`"` + f.Path + `"`), nil
	}
	return []byte(`"` + f.String() + `"`), nil
}

// UnmarshalJSON implements json.Unmarshaler. Accepts either a plain string
// path or an object {"fs_name": "...", "path": "..."}.
func (f *FSPath) UnmarshalJSON(data []byte) error {
	// Try string first
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		fsName, path := ParseFSPath(s)
		f.FSName = fsName
		f.Path = path
		return nil
	}
	// Try object
	var obj struct {
		FSName string `json:"fs_name,omitempty"`
		Path   string `json:"path,omitempty"`
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	f.FSName = obj.FSName
	f.Path = obj.Path
	return nil
}
