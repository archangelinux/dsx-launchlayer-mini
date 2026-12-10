// Package launchlayer is the REST client the controllers use, authenticated with OAuth2 client credentials
package launchlayer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

// the fields of POST /v1/instances
type CreateRequest struct {
	Label        string `json:"label"`
	ProvType     string `json:"prov_type"`
	InstanceType string `json:"instance_type"`
	OSProfile    string `json:"os_profile"`
	// cloud-init the machine runs at first boot: the node's join script from the bootstrap provider
	UserData string `json:"user_data,omitempty"`
}

// an instance as the API returns it; OperationID is present on the create response
type Instance struct {
	ID           string `json:"id"`
	Label        string `json:"label"`
	ProvType     string `json:"prov_type"`
	InstanceType string `json:"instance_type"`
	OSProfile    string `json:"os_profile"`
	Status       string `json:"status"`
	StatusReason string `json:"status_reason,omitempty"`
	IP           string `json:"ip,omitempty"`
	OperationID  string `json:"operation_id,omitempty"`
}

// instance statuses the controller acts on
const (
	StatusReady   = "Ready"
	StatusFailed  = "Failed"
	StatusFlagged = "Flagged"
)

var ErrNotFound = errors.New("launchlayer: not found")

// a non-2xx answer with the API's error body
type APIError struct {
	Status  int
	Code    string `json:"code"`
	Field   string `json:"field,omitempty"`
	Message string `json:"message"`
}

func (e *APIError) Error() string {
	if e.Field != "" {
		return fmt.Sprintf("launchlayer: %d %s (%s): %s", e.Status, e.Code, e.Field, e.Message)
	}
	return fmt.Sprintf("launchlayer: %d %s: %s", e.Status, e.Code, e.Message)
}

type Client struct {
	base string
	http *http.Client
}

// the token source refreshes itself; oauth2.NewClient attaches the bearer to every request
func New(baseURL string, tokens oauth2.TokenSource) *Client {
	c := oauth2.NewClient(context.Background(), tokens)
	c.Timeout = 15 * time.Second
	return &Client{base: strings.TrimRight(baseURL, "/"), http: c}
}

// client credentials against the Keycloak realm that issues tokens for the API, the flow NVKE's CAPLL Secret configures
func ClientCredentials(issuerURL, clientID, clientSecret string, scopes []string) oauth2.TokenSource {
	cfg := clientcredentials.Config{
		ClientID: clientID, ClientSecret: clientSecret, Scopes: scopes,
		TokenURL: strings.TrimRight(issuerURL, "/") + "/protocol/openid-connect/token",
	}
	return cfg.TokenSource(context.Background())
}

func (c *Client) do(ctx context.Context, method, path, key string, body, out any) error {
	var buf io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		buf = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, buf)
	if err != nil {
		return err
	}
	req.Header.Set("X-Agent-Tool", "launchlayermachine")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("launchlayer unreachable: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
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

// key is the Idempotency-Key, so a repeated call returns the instance the first one created
func (c *Client) CreateInstance(ctx context.Context, req CreateRequest, key string) (Instance, error) {
	var out Instance
	err := c.do(ctx, http.MethodPost, "/v1/instances", key, req, &out)
	return out, err
}

func (c *Client) GetInstance(ctx context.Context, id string) (Instance, error) {
	var out Instance
	err := c.do(ctx, http.MethodGet, "/v1/instances/"+url.PathEscape(id), "", nil, &out)
	return out, err
}

// an instance that is already gone counts as deleted
func (c *Client) DeleteInstance(ctx context.Context, id string) error {
	err := c.do(ctx, http.MethodDelete, "/v1/instances/"+url.PathEscape(id), "", nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}
