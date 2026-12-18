// Package inventory defines the public, redacted image inventory.
package inventory

import (
	"regexp"
	"sort"
	"strings"
)

type Server struct {
	Name      string `json:"name"`
	Transport string `json:"transport,omitempty"`
	Source    string `json:"source,omitempty"`
	Enabled   bool   `json:"enabled"`
}

var identifier = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)

func Normalize(servers []Server, supported bool, provider string) bool {
	if len(servers) > 256 || (!supported && len(servers) != 0) {
		return false
	}
	sort.Slice(servers, func(i, j int) bool { return servers[i].Name < servers[j].Name })
	for i, s := range servers {
		if !identifier.MatchString(s.Name) || i > 0 && servers[i-1].Name == s.Name {
			return false
		}
		switch s.Transport {
		case "stdio", "http", "sse", "unknown":
		default:
			return false
		}
		if s.Source != "User config" {
			name, found := strings.CutPrefix(s.Source, "Claude Plugin · ")
			if provider != "claude" || !found || !identifier.MatchString(name) {
				return false
			}
		}
	}
	return true
}
