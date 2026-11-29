package nico

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// starts a fake NICo with the given handler and returns a client pointed at it
func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return New(srv.URL, "test-org", StaticToken("t"))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func TestCreateInstanceSuccess(t *testing.T) {
	var gotAuth, gotRID string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotRID = r.Header.Get("X-Request-ID")
		switch {
		case r.Method == "GET" && r.URL.Path == "/v2/org/test-org/nico/instance":
			writeJSON(w, 200, []Instance{})
		case r.Method == "POST" && r.URL.Path == "/v2/org/test-org/nico/instance":
			var req CreateInstanceRequest
			json.NewDecoder(r.Body).Decode(&req)
			writeJSON(w, 201, Instance{ID: "i-1", Name: req.Name, Status: "Pending"})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	ctx := context.WithValue(context.Background(), RequestIDKey, "req-42")
	in, err := c.CreateInstance(ctx, CreateInstanceRequest{Name: "ws-1", TenantID: "t", VPCID: "v"})
	if err != nil || in.ID != "i-1" || in.Status != "Pending" {
		t.Fatalf("got %+v, %v", in, err)
	}
	if gotAuth != "Bearer t" || gotRID != "req-42" {
		t.Fatalf("headers: auth=%q rid=%q", gotAuth, gotRID)
	}
}

func TestCreateInstanceFindsExistingByName(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			t.Fatal("POST must not happen when the instance already exists")
		}
		if r.URL.Query().Get("name") != "ws-1" {
			t.Errorf("name filter missing: %s", r.URL.RawQuery)
		}
		writeJSON(w, 200, []Instance{{ID: "i-existing", Name: "ws-1", Status: "Ready"}})
	})
	in, err := c.CreateInstance(context.Background(), CreateInstanceRequest{Name: "ws-1"})
	if err != nil || in.ID != "i-existing" {
		t.Fatalf("got %+v, %v", in, err)
	}
}

func TestErrorClassification(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		retryable bool
	}{
		{"500 is retryable", 500, `{"source":"nico","message":"core unavailable"}`, true},
		{"503 is retryable", 503, `{"source":"nico","message":"core unavailable"}`, true},
		{"429 is retryable", 429, `{"source":"nico","message":"capacity exhausted"}`, true},
		{"400 is permanent", 400, `{"source":"nico","message":"vpcId is required"}`, false},
		{"409 is permanent", 409, `{"source":"nico","message":"name in use"}`, false},
		{"body flag overrides status: 500 marked not retryable", 500, `{"message":"uncertain outcome","retryable":false}`, false},
		{"body flag overrides status: 400 marked retryable", 400, `{"message":"try later","retryable":true}`, true},
		{"non-JSON body", 502, `<html>bad gateway</html>`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			})
			_, err := c.GetInstance(context.Background(), "i-1")
			if err == nil {
				t.Fatal("expected an error")
			}
			if IsRetryable(err) != tc.retryable {
				t.Fatalf("IsRetryable = %v, want %v (err: %v)", IsRetryable(err), tc.retryable, err)
			}
			if !strings.Contains(err.Error(), "nico:") {
				t.Fatalf("error should be a *nico.Error, got %T %v", err, err)
			}
		})
	}
}

func TestTimeoutIsRetryable(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
	})
	c.http.Timeout = 50 * time.Millisecond
	_, err := c.GetInstance(context.Background(), "i-1")
	if err == nil || !IsRetryable(err) {
		t.Fatalf("timeout should be retryable, got %v", err)
	}
}

func TestCancelledContextIsNotRetryable(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.GetInstance(ctx, "i-1")
	if err == nil || IsRetryable(err) {
		t.Fatalf("a cancelled request must not be retried, got %v", err)
	}
}

func TestDeleteTreatsNotFoundAsSuccess(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 404, apiError{Source: "nico", Message: "instance not found"})
	})
	if err := c.DeleteInstance(context.Background(), "i-gone"); err != nil {
		t.Fatalf("expected nil for an already-deleted instance, got %v", err)
	}
}

func TestEnsureVPCCreatesWhenMissing(t *testing.T) {
	posted := false
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "GET":
			writeJSON(w, 200, []VPC{{ID: "v-other", Name: "someone-else"}})
		case "POST":
			posted = true
			writeJSON(w, 201, VPC{ID: "v-new", Name: "orange-org", Status: "Pending"})
		}
	})
	v, err := c.EnsureVPC(context.Background(), CreateVPCRequest{Name: "orange-org", SiteID: "s"})
	if err != nil || v.ID != "v-new" || !posted {
		t.Fatalf("got %+v err=%v posted=%v", v, err, posted)
	}
}

func TestInstanceIP(t *testing.T) {
	in := Instance{Interfaces: []Interface{{Status: "Pending"}, {IPAddresses: []string{"10.0.0.7"}, Status: "Ready"}}}
	if in.IP() != "10.0.0.7" {
		t.Fatalf("IP() = %q", in.IP())
	}
	if (Instance{}).IP() != "" {
		t.Fatal("empty instance should have no IP")
	}
}
