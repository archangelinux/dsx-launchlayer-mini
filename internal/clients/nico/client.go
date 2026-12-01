package nico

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

// supplies a bearer token for each request
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

type Client struct {
	baseURL string // e.g. http://localhost:18388
	org     string // NICo org name in the path, e.g. test-org
	apiName string // path segment after the org: nico for NICo, carbide for nico-sim
	tokens  TokenSource
	http    *http.Client
}

func New(baseURL, org string, tokens TokenSource) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		org:     org,
		apiName: "nico",
		tokens:  tokens,
		http:    &http.Client{Timeout: 15 * time.Second},
	}
}

// nico-sim serves the same API under /v2/org/{org}/carbide/ instead of /nico/
func (c *Client) WithAPIName(name string) *Client {
	if name != "" {
		c.apiName = name
	}
	return c
}

type ctxKey string

// request id placed in the context by the API layer and forwarded to NICo
const RequestIDKey ctxKey = "request-id"

// sends one request, decodes an error body into *Error, and decodes a success body into out
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var buf io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		buf = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+"/v2/org/"+c.org+"/"+c.apiName+path, buf)
	if err != nil {
		return err
	}
	token, err := c.tokens.Token(ctx)
	if err != nil {
		return &Error{Message: "token: " + err.Error(), Retryable: true}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if rid, ok := ctx.Value(RequestIDKey).(string); ok && rid != "" {
		req.Header.Set("X-Request-ID", rid)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		// timeouts, connection refused, and context cancellation all land here
		return &Error{Message: err.Error(), Retryable: ctx.Err() == nil}
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return classify(resp)
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// turns a non-2xx response into *Error, using NICo's retryable flag when present
func classify(resp *http.Response) *Error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	e := &Error{Status: resp.StatusCode, Message: strings.TrimSpace(string(raw))}
	var body apiError
	if json.Unmarshal(raw, &body) == nil && body.Message != "" {
		e.Message = body.Message
	}
	switch {
	case body.Retryable != nil:
		e.Retryable = *body.Retryable
	case resp.StatusCode == http.StatusTooManyRequests, resp.StatusCode >= 500:
		e.Retryable = true
	}
	return e
}

func (c *Client) ListMachines(ctx context.Context) ([]Machine, error) {
	var out []Machine
	err := c.do(ctx, http.MethodGet, "/machine", nil, &out)
	return out, err
}

// returns the VPC with this name, creating it when none exists
func (c *Client) EnsureVPC(ctx context.Context, req CreateVPCRequest) (VPC, error) {
	var existing []VPC
	if err := c.do(ctx, http.MethodGet, "/vpc?query="+url.QueryEscape(req.Name), nil, &existing); err != nil {
		return VPC{}, err
	}
	for _, v := range existing {
		if v.Name == req.Name {
			return v, nil
		}
	}
	var created VPC
	err := c.do(ctx, http.MethodPost, "/vpc", req, &created)
	return created, err
}

// returns the instance with this name, creating it when none exists
// NICo has no idempotency key, so the name carries that role
func (c *Client) CreateInstance(ctx context.Context, req CreateInstanceRequest) (Instance, error) {
	var existing []Instance
	if err := c.do(ctx, http.MethodGet, "/instance?name="+url.QueryEscape(req.Name), nil, &existing); err != nil {
		return Instance{}, err
	}
	for _, in := range existing {
		if in.Name == req.Name {
			return in, nil
		}
	}
	var created Instance
	err := c.do(ctx, http.MethodPost, "/instance", req, &created)
	return created, err
}

func (c *Client) GetInstance(ctx context.Context, id string) (Instance, error) {
	var out Instance
	err := c.do(ctx, http.MethodGet, "/instance/"+url.PathEscape(id), nil, &out)
	return out, err
}

// an instance that is already gone counts as deleted
func (c *Client) DeleteInstance(ctx context.Context, id string) error {
	err := c.do(ctx, http.MethodDelete, "/instance/"+url.PathEscape(id), nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

func (c *Client) RebootInstance(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPatch, "/instance/"+url.PathEscape(id), rebootRequest{TriggerReboot: true}, nil)
}

// first IPv4 address NICo assigned, or "" while the interface is still Pending
func (in Instance) IP() string {
	for _, i := range in.Interfaces {
		if len(i.IPAddresses) > 0 {
			return i.IPAddresses[0]
		}
	}
	return ""
}

// obtains tokens from NICo's dev-stack Keycloak with the password grant and caches them until near expiry
type KeycloakPasswordSource struct {
	TokenURL, ClientID, ClientSecret, Username, Password string

	mu     sync.Mutex // worker goroutines share one source
	token  string
	expiry time.Time
}

func (k *KeycloakPasswordSource) Token(ctx context.Context) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.token != "" && time.Until(k.expiry) > 30*time.Second {
		return k.token, nil
	}
	form := url.Values{
		"grant_type":    {"password"},
		"client_id":     {k.ClientID},
		"client_secret": {k.ClientSecret},
		"username":      {k.Username},
		"password":      {k.Password},
	}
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
