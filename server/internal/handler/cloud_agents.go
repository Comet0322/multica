package handler

import (
	"context"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/omaruntime"
	"github.com/multica-ai/multica/server/internal/qoderruntime"
)

// isCloudAgentProvider reports whether agents on provider run on a cloud
// agent provider's own configuration and are validated when saved.
func isCloudAgentProvider(provider string) bool {
	return provider == qoderruntime.Provider || provider == omaruntime.Provider
}

// cloudAgentServiceName names the cloud agent provider behind provider, or
// "" for other providers.
func cloudAgentServiceName(provider string) string {
	switch provider {
	case qoderruntime.Provider:
		return "Qoder Cloud Agents"
	case omaruntime.Provider:
		return "Open Managed Agents"
	}
	return ""
}

// validateCloudAgentConfig checks the runtime_config binding the provider's
// bridge reads when it claims a task.
func (h *Handler) validateCloudAgentConfig(ctx context.Context, provider string, ws pgtype.UUID, raw []byte) error {
	if provider == omaruntime.Provider {
		return h.validateOMAAgentConfig(ctx, ws, raw)
	}
	return validateQoderAgentConfig(raw)
}
