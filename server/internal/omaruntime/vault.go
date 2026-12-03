package omaruntime

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// VaultSpec is what one run needs its issue's vault to hold: a static bearer
// for each MCP server's URL, valued with the run's task token. OMA's MCP proxy
// reads the vault on every call and attaches the bearer outside the sandbox,
// so the token never reaches the sandbox and a session keeps working when a
// later run replaces it.
type VaultSpec struct {
	// VaultID is the issue's vault as the issue's earlier session recorded it;
	// empty on the issue's first run, or when that vault is gone.
	VaultID     string
	DisplayName string
	Metadata    map[string]string
	URLs        []string
	// Token is the task token. It goes into the credentials and nowhere else.
	Ticket string
}

type vaultInfo struct {
	ID         string `json:"id"`
	ArchivedAt string `json:"archived_at"`
}

type vaultCredential struct {
	ID   string `json:"id"`
	Auth struct {
		Type         string `json:"type"`
		MCPServerURL string `json:"mcp_server_url"`
	} `json:"auth"`
}

// PrepareVault returns the vault a run uses, holding spec.Ticket as the bearer
// of every URL. It creates what is missing and replaces what exists, so
// running it twice leaves one vault with one credential per URL, and a run
// that crashed after it can start over. A vault that no longer exists is
// replaced by a new one.
func (c *Client) PrepareVault(ctx context.Context, spec VaultSpec) (string, error) {
	if spec.Ticket == "" {
		return "", fmt.Errorf("task token is required to prepare the vault")
	}
	id := spec.VaultID
	if id != "" {
		var v vaultInfo
		err := c.call(ctx, http.MethodGet, "/vaults/"+url.PathEscape(id), nil, &v)
		switch {
		case err == nil && v.ArchivedAt == "":
		case err == nil || notFound(err):
			id = ""
		default:
			return "", fmt.Errorf("read OMA vault: %w", err)
		}
	}
	if id == "" {
		var v vaultInfo
		body := map[string]any{"display_name": spec.DisplayName, "metadata": spec.Metadata}
		if err := c.call(ctx, http.MethodPost, "/vaults", body, &v); err != nil {
			return "", fmt.Errorf("create OMA vault: %w", err)
		}
		if v.ID == "" {
			return "", fmt.Errorf("OMA create vault returned no ID")
		}
		id = v.ID
	}
	existing, err := c.listCredentials(ctx, id)
	if err != nil {
		return "", err
	}
	for _, u := range spec.URLs {
		credID := existing[u]
		if credID == "" {
			createErr := c.createBearer(ctx, id, u, spec.Ticket)
			if createErr == nil {
				continue
			}
			// An earlier run that crashed, or a concurrent one, may have
			// created it; OMA refuses a second credential for one URL.
			if !definitelyRejected(createErr) {
				return "", fmt.Errorf("create OMA vault credential: %w", createErr)
			}
			if existing, err = c.listCredentials(ctx, id); err != nil {
				return "", err
			}
			if credID = existing[u]; credID == "" {
				return "", fmt.Errorf("create OMA vault credential: %w", createErr)
			}
		}
		update := map[string]any{"auth": map[string]string{"type": "static_bearer", "token": spec.Ticket}}
		if err := c.call(ctx, http.MethodPost, "/vaults/"+url.PathEscape(id)+"/credentials/"+url.PathEscape(credID), update, nil); err != nil {
			return "", fmt.Errorf("replace OMA vault credential: %w", err)
		}
	}
	return id, nil
}

func (c *Client) createBearer(ctx context.Context, vaultID, mcpURL, ticket string) error {
	body := map[string]any{
		"display_name": "Multica task token",
		"auth":         map[string]string{"type": "static_bearer", "token": ticket, "mcp_server_url": mcpURL},
	}
	return c.call(ctx, http.MethodPost, "/vaults/"+url.PathEscape(vaultID)+"/credentials", body, nil)
}

// maxCredentialPages bounds a vault's credential listing; the issue's vault
// holds two.
const maxCredentialPages = 5

// listCredentials maps the vault's static bearers by MCP server URL.
func (c *Client) listCredentials(ctx context.Context, vaultID string) (map[string]string, error) {
	q := url.Values{"limit": {"100"}}
	byURL := map[string]string{}
	for range maxCredentialPages {
		var page struct {
			Data     []vaultCredential `json:"data"`
			NextPage *string           `json:"next_page"`
		}
		if err := c.call(ctx, http.MethodGet, "/vaults/"+url.PathEscape(vaultID)+"/credentials?"+q.Encode(), nil, &page); err != nil {
			return nil, fmt.Errorf("list OMA vault credentials: %w", err)
		}
		for _, cred := range page.Data {
			if cred.ID != "" && cred.Auth.Type == "static_bearer" {
				byURL[cred.Auth.MCPServerURL] = cred.ID
			}
		}
		if page.NextPage == nil || *page.NextPage == "" || *page.NextPage == q.Get("page") {
			return byURL, nil
		}
		q.Set("page", *page.NextPage)
	}
	return byURL, nil
}

// SessionVault returns the vault a session was created with, "" when it has
// none or no longer exists. The issue's earlier session is where the next run
// finds the issue's vault, so Multica keeps no vault state of its own.
func (c *Client) SessionVault(ctx context.Context, sessionID string) (string, error) {
	var info sessionInfo
	if err := c.call(ctx, http.MethodGet, "/sessions/"+url.PathEscape(sessionID), nil, &info); err != nil {
		if notFound(err) {
			return "", nil
		}
		return "", fmt.Errorf("read OMA session: %w", err)
	}
	if len(info.VaultIDs) != 1 {
		return "", nil
	}
	return info.VaultIDs[0], nil
}
