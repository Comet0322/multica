package daemon

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/multica-ai/multica/server/internal/inventory"
)

var errInvalidMcpInventory = errors.New("invalid image MCP inventory")

// The image exporter must fail closed where live discovery tolerates partial
// config. Never return parser or filesystem diagnostics across the CLI boundary.
func exportMcpInventory(home, provider string) ([]inventory.Server, bool, error) {
	path, key, source, format := runtimeMcpLocation(home, provider)
	out := []inventory.Server{}
	if path == "" {
		return out, false, nil
	}
	required := false
	if provider == "opencode" {
		format = "jsonc"
		if selected := os.Getenv("OPENCODE_CONFIG"); selected != "" {
			path, required = selected, true
		} else if _, err := os.Lstat(path); os.IsNotExist(err) {
			path += "c"
		}
	}
	seen := map[string]bool{}
	collect := func(path, key, source, format string, required bool) error {
		if !filepath.IsAbs(path) {
			return errInvalidMcpInventory
		}
		raw, err := imageConfig(path, required)
		if err != nil || raw == nil {
			return err
		}
		cfg, err := unmarshalRuntimeMcpConfig(raw, format)
		if err != nil || cfg == nil {
			return errInvalidMcpInventory
		}
		current := cfg
		for _, part := range strings.Split(key, ".") {
			value, present := current[part]
			if !present {
				return nil
			}
			var ok bool
			current, ok = value.(map[string]any)
			if !ok {
				return errInvalidMcpInventory
			}
		}
		servers, _ := runtimeMcpServersForProvider(provider, key, cfg)
		if len(servers) > 256 {
			return errInvalidMcpInventory
		}
		for _, value := range servers {
			if !validMcpEntry(value) {
				return errInvalidMcpInventory
			}
		}
		summaries := runtimeMcpSummaries(servers, source)
		if len(summaries) != len(servers) {
			return errInvalidMcpInventory
		}
		for _, server := range summaries {
			if !seen[server.Name] {
				seen[server.Name] = true
				out = append(out, server)
			}
		}
		return nil
	}
	if err := collect(path, key, source, format, required); err != nil {
		return nil, true, err
	}
	if provider == "claude" {
		plugins, err := resolveClaudePlugins(home, func(path string) ([]byte, error) { return imageConfig(path, false) })
		if err != nil {
			return nil, true, err
		}
		for _, plugin := range plugins {
			raw, err := imageConfig(filepath.Join(plugin.InstallPath, ".claude-plugin", "plugin.json"), false)
			var manifest claudePluginManifest
			if err != nil || (raw != nil && json.Unmarshal(raw, &manifest) != nil) {
				return nil, true, errInvalidMcpInventory
			}
			for _, p := range claudePluginComponentPaths(plugin.InstallPath, manifest.MCPServers, filepath.Join(plugin.InstallPath, ".mcp.json")) {
				if err := collect(p, key, "Claude Plugin · "+plugin.Name, "json", false); err != nil {
					return nil, true, err
				}
			}
		}
	}
	if !inventory.Normalize(out, true, provider) {
		return nil, true, errInvalidMcpInventory
	}
	return out, true, nil
}

func imageConfig(path string, required bool) ([]byte, error) {
	info, err := os.Lstat(path)
	if !required && os.IsNotExist(err) {
		return nil, nil
	}
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		info, err = os.Stat(path)
	}
	if err != nil || !info.Mode().IsRegular() {
		return nil, errInvalidMcpInventory
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errInvalidMcpInventory
	}
	defer f.Close()
	const maxSize = 8 << 20
	raw, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil || len(raw) > maxSize {
		return nil, errInvalidMcpInventory
	}
	return raw, nil
}

func validMcpEntry(value any) bool {
	entry, ok := value.(map[string]any)
	if !ok {
		return false
	}
	for _, field := range []string{"enabled", "disabled"} {
		if v, exists := entry[field]; exists {
			if _, ok := v.(bool); !ok {
				return false
			}
		}
	}
	for _, field := range []string{"type", "url"} {
		if v, exists := entry[field]; exists {
			if str, ok := v.(string); !ok || strings.TrimSpace(str) == "" {
				return false
			}
		}
	}
	if v, exists := entry["command"]; exists {
		switch command := v.(type) {
		case string:
			if strings.TrimSpace(command) == "" {
				return false
			}
		case []any:
			if len(command) == 0 {
				return false
			}
			for _, arg := range command {
				if _, ok := arg.(string); !ok {
					return false
				}
			}
		default:
			return false
		}
	}
	return true
}
