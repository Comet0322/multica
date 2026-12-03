package omaruntime

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func startServer(t *testing.T, h http.Handler) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL
}

func TestNewClientBaseURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"http://oma.oma.svc.cluster.local:8787/v1": true,
		"https://oma.example.com/v1/":              true,
		"http://127.0.0.1:8787/v1":                 true,
		"ftp://oma/v1":                             false,
		"http://user:pw@oma/v1":                    false,
		"http://oma/v1?x=1":                        false,
		"oma/v1":                                   false,
	} {
		if _, err := NewClient(raw, "k"); (err == nil) != ok {
			t.Errorf("%s: err = %v", raw, err)
		}
	}
	if _, err := NewClient("http://oma/v1", " "); err == nil {
		t.Error("empty API key accepted")
	}
}

func TestRequestsCarryOnlyTheBearer(t *testing.T) {
	var got *http.Request
	url := startServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		io.WriteString(w, `{"id":"env_1"}`)
	}))
	c, err := NewClient(url+"/v1/", "oma-key")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.CheckEnvironment(context.Background(), "env_1"); err != nil {
		t.Fatal(err)
	}
	if got.URL.Path != "/v1/environments/env_1" || got.Header.Get("Authorization") != "Bearer oma-key" {
		t.Fatalf("path = %s, authorization = %q", got.URL.Path, got.Header.Get("Authorization"))
	}
	for _, h := range []string{"anthropic-version", "anthropic-beta", "anthropic-workspace-id", "X-Workspace-ID"} {
		if got.Header.Get(h) != "" {
			t.Errorf("%s sent to OMA", h)
		}
	}
}

func TestCheckLooksUpEnvironmentAndAgent(t *testing.T) {
	url := startServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/environments/env_1":
			io.WriteString(w, `{"id":"env_1"}`)
		case "/agents/agent__3EAR":
			io.WriteString(w, `{"id":"agent__3EAR"}`)
		case "/agents/agent_mismatch":
			io.WriteString(w, `{"id":"agent_other"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	c, _ := NewClient(url, "k")
	ctx := context.Background()
	if err := c.CheckEnvironment(ctx, "env_1"); err != nil {
		t.Fatal(err)
	}
	// IDs are checked by lookup, not by prefix.
	if err := c.CheckAgent(ctx, "agent__3EAR"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"agent_missing", "agent_mismatch", ""} {
		if err := c.CheckAgent(ctx, id); err == nil {
			t.Errorf("agent %q accepted", id)
		}
	}
	if err := c.CheckEnvironment(ctx, "env_missing"); err == nil {
		t.Error("missing environment accepted")
	}
}

func TestClientRefusesRedirectsAndRedactsErrors(t *testing.T) {
	url := startServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://elsewhere.test/steal", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":{"message":"sensitive-secret"}}`)
	}))
	c, _ := NewClient(url, "k")
	err := c.call(context.Background(), http.MethodGet, "/redirect", nil, nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusFound {
		t.Fatalf("redirect followed: %v", err)
	}
	err = c.call(context.Background(), http.MethodGet, "/sessions/s", nil, nil)
	if err == nil || strings.Contains(err.Error(), "sensitive-secret") || strings.Contains(err.Error(), url) {
		t.Fatalf("unsafe or missing error: %v", err)
	}
}

func TestErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		name               string
		status             int
		retryAfter         string
		rateLimited        bool
		definitelyRejected bool
		delay              time.Duration
	}{
		{"rate limited with retry-after", 429, "7", true, false, 7 * time.Second},
		{"rate limited without retry-after", 429, "", true, false, 30 * time.Second},
		{"not found", 404, "", false, true, 30 * time.Second},
		{"bad request", 400, "", false, true, 30 * time.Second},
		{"request timeout", 408, "", false, false, 30 * time.Second},
		{"server error", 500, "", false, false, 30 * time.Second},
		{"overloaded", 529, "3", false, false, 3 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url := startServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.WriteHeader(tc.status)
			}))
			c, _ := NewClient(url, "k")
			err := c.call(context.Background(), http.MethodGet, "/sessions/s", nil, nil)
			if rateLimited(err) != tc.rateLimited || definitelyRejected(err) != tc.definitelyRejected {
				t.Fatalf("rateLimited = %v, definitelyRejected = %v", rateLimited(err), definitelyRejected(err))
			}
			if got := retryDelay(err); got != tc.delay {
				t.Fatalf("retryDelay = %v, want %v", got, tc.delay)
			}
		})
	}
}

func TestAPIErrorKeepsOnlyAShortCodeOf4xxAnswers(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		body, want string
	}{
		{"coded conflict", 409, `{"code":"active_duplicate_issue","error":"leaks a title"}`, "active_duplicate_issue"},
		{"not JSON", 409, `<html>`, ""},
		{"code with other characters", 409, `{"code":"Bad Code!"}`, ""},
		{"code too long", 409, `{"code":"` + strings.Repeat("a", 65) + `"}`, ""},
		{"5xx", 503, `{"code":"overloaded"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer s.Close()
			err := newClient("Multica", s.URL, "k", "").call(context.Background(), http.MethodPost, "/x", map[string]string{}, nil)
			var ae *APIError
			if !errors.As(err, &ae) || ae.Status != tc.status || ae.Code != tc.want || strings.Contains(err.Error(), "leaks") {
				t.Fatalf("err = %v, code = %q", err, ae.Code)
			}
		})
	}
}
