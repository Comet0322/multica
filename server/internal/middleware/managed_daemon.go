package middleware

import "strings"

// managedDaemonPrefixes maps the reserved daemon_id prefix of each server-run
// cloud agent bridge to the one provider its token may register. A token
// under one of these prefixes is governed by its cloud_agent_connection, not
// by an owner binding.
var managedDaemonPrefixes = map[string]string{
	"qoder-managed-": "qoder_cloud",
	"oma-managed-":   "open_managed_agents",
}

// ManagedDaemonProvider returns the provider of a server-run bridge's daemon
// ID, or "" for an ordinary daemon.
func ManagedDaemonProvider(daemonID string) string {
	for prefix, provider := range managedDaemonPrefixes {
		if strings.HasPrefix(daemonID, prefix) {
			return provider
		}
	}
	return ""
}

// IsManagedProvider reports whether runtimes of provider may only be
// registered by its server-run bridge or a workspace administrator.
func IsManagedProvider(provider string) bool {
	for _, p := range managedDaemonPrefixes {
		if p == provider {
			return true
		}
	}
	return false
}
