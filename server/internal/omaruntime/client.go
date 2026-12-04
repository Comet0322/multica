package omaruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client speaks the Managed Agents API of one OMA connection, or, built by
// newMulticaClient, the Multica daemon API the bridge reports to.
type Client struct {
	base, ticket string
	// service names the API in errors.
	service string
	// workspaceID, when set, is sent as X-Workspace-ID.
	workspaceID string
	// capabilities, when set, is sent as X-Client-Capabilities.
	capabilities string
	http         *http.Client
}

// APIError is a non-2xx answer. It never carries the response body or URL,
// which may echo credentials or task content.
type APIError struct {
	Service string
	Status  int
	// Code is the machine-readable "code" of a 4xx JSON error body, such as
	// Multica's active_duplicate_issue; empty when there is none.
	Code string
	// RetryAfter is the server's Retry-After hint; zero when absent or unparsable.
	RetryAfter time.Duration
}

func (e *APIError) Error() string { return fmt.Sprintf("%s API returned HTTP %d", e.Service, e.Status) }

// TransportError is a request that got no answer, or no whole one: refused,
// reset, timed out. Like APIError it carries no URL, which may name hosts and
// task content.
type TransportError struct{ Service, What string }

func (e *TransportError) Error() string { return e.Service + " " + e.What }

// NewClient builds a client for an OMA base URL such as http://oma:8787/v1.
// Plain http is accepted on any host: in-cluster traffic is protected by the mesh.
func NewClient(baseURL, apiTicket string) (*Client, error) {
	base, err := apiBase(baseURL)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(apiTicket) == "" {
		return nil, fmt.Errorf("OMA API key is required")
	}
	return newClient("OMA", base, apiTicket, ""), nil
}

func newClient(service, base, ticket, workspaceID string) *Client {
	return &Client{base: base, ticket: ticket, service: service, workspaceID: workspaceID, http: &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func apiBase(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("OMA base URL must be an http(s) URL without credentials, query or fragment")
	}
	return strings.TrimRight(raw, "/"), nil
}

const maxResponseBytes = 8 << 20

func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	contentType := ""
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body, contentType = bytes.NewReader(b), "application/json"
	}
	return c.send(ctx, method, path, contentType, body, out)
}

// send runs one request. out is decoded from the JSON answer, or, when it is
// a *[]byte, receives the answer as it came.
func (c *Client) send(ctx context.Context, method, path, contentType string, body io.Reader, out any) error {
	return c.sendOn(c.http, ctx, method, path, contentType, body, out)
}

// bulkTimeout bounds one request that moves a file, which the 30 s of an
// ordinary call cannot cover.
const bulkTimeout = 2 * time.Minute

// bulk is the client for requests that move a file. It follows redirects
// only when asked to: a download may be redirected to storage, an API call
// may not.
func (c *Client) bulk(followRedirects bool) *http.Client {
	client := &http.Client{Timeout: bulkTimeout, Transport: c.http.Transport}
	if !followRedirects {
		client.CheckRedirect = c.http.CheckRedirect
	}
	return client
}

func (c *Client) sendOn(client *http.Client, ctx context.Context, method, path, contentType string, body io.Reader, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return fmt.Errorf("build %s request: %w", c.service, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.ticket)
	req.Header.Set("Accept", "application/json")
	if c.workspaceID != "" {
		req.Header.Set("X-Workspace-ID", c.workspaceID)
	}
	if c.capabilities != "" {
		req.Header.Set("X-Client-Capabilities", c.capabilities)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &TransportError{c.service, "API transport failed"}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &APIError{Service: c.service, Status: resp.StatusCode, Code: errorCode(resp), RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return &TransportError{c.service, "response read failed"}
	}
	if len(b) > maxResponseBytes {
		return fmt.Errorf("%s response exceeds 8 MiB", c.service)
	}
	if raw, ok := out.(*[]byte); ok {
		*raw = b
		return nil
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return fmt.Errorf("invalid %s JSON response", c.service)
		}
	}
	return nil
}

// errorCode reads the "code" field of a 4xx JSON body, as short lowercase
// words; the body itself is never kept.
func errorCode(resp *http.Response) string {
	if resp.StatusCode < 400 || resp.StatusCode >= 500 {
		return ""
	}
	var coded struct {
		Code string `json:"code"`
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil || json.Unmarshal(b, &coded) != nil || len(coded.Code) > 64 || strings.Trim(coded.Code, "abcdefghijklmnopqrstuvwxyz_") != "" {
		return ""
	}
	return coded.Code
}

const defaultRetryDelay = 30 * time.Second

// retryDelay honours a Retry-After hint and otherwise backs off by a fixed delay.
func retryDelay(err error) time.Duration {
	var ae *APIError
	if errors.As(err, &ae) && ae.RetryAfter > 0 {
		return ae.RetryAfter
	}
	return defaultRetryDelay
}

func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds > 0 {
			return time.Duration(seconds) * time.Second
		}
		return 0
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return at.Sub(now)
	}
	return 0
}

func rateLimited(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusTooManyRequests
}

// definitelyRejected means OMA refused the request, so it had no effect.
func definitelyRejected(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500 && ae.Status != http.StatusRequestTimeout && ae.Status != http.StatusTooManyRequests
}

func notFound(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

// CheckEnvironment confirms the key can read the environment.
func (c *Client) CheckEnvironment(ctx context.Context, id string) error {
	return c.checkIdentity(ctx, "/environments/", id, "OMA environment")
}

// CheckAgent confirms the key can read the agent a Multica agent is bound to.
func (c *Client) CheckAgent(ctx context.Context, id string) error {
	return c.checkIdentity(ctx, "/agents/", id, "OMA agent")
}

func (c *Client) checkIdentity(ctx context.Context, prefix, id, name string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("%s ID is required", name)
	}
	var res struct {
		ID string `json:"id"`
	}
	if err := c.call(ctx, http.MethodGet, prefix+url.PathEscape(id), nil, &res); err != nil {
		return fmt.Errorf("validate %s: %w", name, err)
	}
	if res.ID != id {
		return fmt.Errorf("validate %s: unexpected resource identity", name)
	}
	return nil
}

// Agent is an OMA agent as the agent picker shows it.
type Agent struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// maxAgentPages bounds ListAgents; a workspace's agents fit in far fewer.
const maxAgentPages = 10

// ListAgents lists the agents the key can read, newest first.
func (c *Client) ListAgents(ctx context.Context) ([]Agent, error) {
	q := url.Values{"limit": {"100"}}
	agents := []Agent{}
	for range maxAgentPages {
		var page struct {
			Data     []Agent `json:"data"`
			NextPage *string `json:"next_page"`
		}
		if err := c.call(ctx, http.MethodGet, "/agents?"+q.Encode(), nil, &page); err != nil {
			return nil, fmt.Errorf("list OMA agents: %w", err)
		}
		for _, a := range page.Data {
			if a.ID != "" {
				agents = append(agents, Agent{ID: a.ID, Name: a.Name})
			}
		}
		if page.NextPage == nil || *page.NextPage == "" || *page.NextPage == q.Get("page") {
			return agents, nil
		}
		q.Set("page", *page.NextPage)
	}
	return agents, nil
}

// AgentDetail is what a session needs to know of the OMA agent it runs: its
// model, whose id an effort override keeps, and its own skills, which a
// session's skills would replace.
type AgentDetail struct {
	ModelID string
	Skills  []SkillRef
}

// AgentDetail reads an OMA agent's current model and skills.
func (c *Client) AgentDetail(ctx context.Context, id string) (AgentDetail, error) {
	var res struct {
		Model  json.RawMessage `json:"model"`
		Skills []SkillRef      `json:"skills"`
	}
	if err := c.call(ctx, http.MethodGet, "/agents/"+url.PathEscape(id), nil, &res); err != nil {
		return AgentDetail{}, fmt.Errorf("read OMA agent: %w", err)
	}
	detail := AgentDetail{Skills: res.Skills}
	if json.Unmarshal(res.Model, &detail.ModelID) != nil {
		var model struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(res.Model, &model)
		detail.ModelID = model.ID
	}
	return detail, nil
}

// HasModel reports whether OMA has a model by this ID: a model card the
// workspace can use. A model it does not know is false, not an error.
func (c *Client) HasModel(ctx context.Context, id string) (bool, error) {
	var res struct {
		ID string `json:"id"`
	}
	err := c.call(ctx, http.MethodGet, "/models/"+url.PathEscape(id), nil, &res)
	if notFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look up OMA model: %w", err)
	}
	return res.ID == id, nil
}
