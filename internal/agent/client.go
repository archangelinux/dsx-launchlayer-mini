package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// an error the API returned, phrased for the agent to act on
type APIError struct {
	Status  int
	Code    string `json:"code"`
	Field   string `json:"field,omitempty"`
	Message string `json:"message"`
}

func (e *APIError) Error() string {
	if e.Field != "" {
		return fmt.Sprintf("%s (%s): %s", e.Code, e.Field, e.Message)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// supplies the agent's bearer token
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// calls launchlayer-mini's REST API as the agent's organization
type Client struct {
	baseURL string
	tokens  TokenSource
	http    *http.Client
}

func NewClient(baseURL string, tokens TokenSource) *Client {
	return &Client{baseURL: strings.TrimRight(baseURL, "/"), tokens: tokens, http: &http.Client{Timeout: 15 * time.Second}}
}

// sends one request; tool names the MCP tool for the audit log, key is the Idempotency-Key when set
func (c *Client) do(ctx context.Context, tool, method, path, key string, body, out any) error {
	var buf io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		buf = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, buf)
	if err != nil {
		return err
	}
	token, err := c.tokens.Token(ctx)
	if err != nil {
		return fmt.Errorf("authentication: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Agent-Tool", tool)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("launchlayer-mini unreachable: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var wrapped struct {
			Error APIError `json:"error"`
		}
		if json.Unmarshal(raw, &wrapped) == nil && wrapped.Error.Code != "" {
			wrapped.Error.Status = resp.StatusCode
			return &wrapped.Error
		}
		return &APIError{Status: resp.StatusCode, Code: "http_" + fmt.Sprint(resp.StatusCode), Message: strings.TrimSpace(string(raw))}
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func (c *Client) ListInstances(ctx context.Context) (json.RawMessage, error) {
	var out struct {
		Instances json.RawMessage `json:"instances"`
	}
	err := c.do(ctx, "list_instances", http.MethodGet, "/v1/instances", "", nil, &out)
	return out.Instances, err
}

func (c *Client) GetInstance(ctx context.Context, id string) (json.RawMessage, error) {
	var out json.RawMessage
	err := c.do(ctx, "get_instance", http.MethodGet, "/v1/instances/"+url.PathEscape(id), "", nil, &out)
	return out, err
}

func (c *Client) GetOperation(ctx context.Context, id string) (json.RawMessage, error) {
	var out json.RawMessage
	err := c.do(ctx, "get_operation", http.MethodGet, "/v1/operations/"+url.PathEscape(id), "", nil, &out)
	return out, err
}

type Plan struct {
	PlanID    string          `json:"plan_id"`
	Request   json.RawMessage `json:"request"`
	ExpiresAt time.Time       `json:"expires_at"`
}

func (c *Client) Plan(ctx context.Context, req any) (Plan, error) {
	var out Plan
	err := c.do(ctx, "plan_instance", http.MethodPost, "/v1/plans", "", req, &out)
	return out, err
}

// the plan id doubles as the idempotency key, so a plan is executed at most once
func (c *Client) CreateFromPlan(ctx context.Context, planID string) (json.RawMessage, error) {
	var out json.RawMessage
	err := c.do(ctx, "create_instance", http.MethodPost, "/v1/instances", planID, map[string]string{"plan_id": planID}, &out)
	return out, err
}

func (c *Client) Delete(ctx context.Context, id string) (json.RawMessage, error) {
	var out json.RawMessage
	err := c.do(ctx, "delete_instance", http.MethodDelete, "/v1/instances/"+url.PathEscape(id), "", nil, &out)
	return out, err
}

func (c *Client) Reboot(ctx context.Context, id string) (json.RawMessage, error) {
	var out json.RawMessage
	err := c.do(ctx, "reboot_instance", http.MethodPost, "/v1/instances/"+url.PathEscape(id)+"/reboot", "", nil, &out)
	return out, err
}

// obtains tokens with the OAuth2 client credentials grant and caches them until near expiry
type ClientCredentials struct {
	TokenURL, ClientID, ClientSecret string

	mu     sync.Mutex
	token  string
	expiry time.Time
}

func (k *ClientCredentials) Token(ctx context.Context) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.token != "" && time.Until(k.expiry) > 30*time.Second {
		return k.token, nil
	}
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {k.ClientID}, "client_secret": {k.ClientSecret}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, k.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("keycloak token: status %d", resp.StatusCode)
	}
	var body struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", err
	}
	k.token = body.AccessToken
	k.expiry = time.Now().Add(time.Duration(body.ExpiresIn) * time.Second)
	return k.token, nil
}

// returns a fixed token; for tests
type StaticToken string

func (s StaticToken) Token(context.Context) (string, error) { return string(s), nil }
