package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// a fake launchlayer-mini: enough of the REST API for the tools, recording what was called
type fakeAPI struct {
	mu       sync.Mutex
	calls    []string // "tool method path"
	keys     []string // Idempotency-Key headers seen on creates
	plans    map[string]bool
	deleted  []string
	rebooted []string
}

func newFakeAPI(t *testing.T) (*fakeAPI, *Client) {
	t.Helper()
	f := &fakeAPI{plans: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, NewClient(srv.URL, StaticToken("agent-token"))
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls = append(f.calls, r.Header.Get("X-Agent-Tool")+" "+r.Method+" "+r.URL.Path)
	f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer agent-token" {
		writeJSON(w, 401, map[string]any{"error": map[string]string{"code": "unauthenticated", "message": "no token"}})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == "GET" && r.URL.Path == "/v1/instances":
		w.Write([]byte(`{"instances":[{"id":"i-1","label":"demo","status":"Ready"}]}`))
	case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/v1/instances/"):
		w.Write([]byte(`{"id":"i-1","status":"Ready"}`))
	case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/v1/operations/"):
		w.Write([]byte(`{"id":"op-1","state":"succeeded"}`))
	case r.Method == "POST" && r.URL.Path == "/v1/plans":
		var req map[string]string
		json.NewDecoder(r.Body).Decode(&req)
		if req["instance_type"] == "large" {
			writeJSON(w, 400, map[string]any{"error": map[string]string{"code": "invalid_argument", "field": "instance_type",
				"message": "instance_type for bare_metal must be one of bm-gpu-8x; you sent large"}})
			return
		}
		f.mu.Lock()
		f.plans["plan-1"] = true
		f.mu.Unlock()
		writeJSON(w, 201, map[string]any{"plan_id": "plan-1", "request": req, "expires_at": time.Now().Add(5 * time.Minute)})
	case r.Method == "POST" && r.URL.Path == "/v1/instances":
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.keys = append(f.keys, r.Header.Get("Idempotency-Key"))
		known := f.plans[body["plan_id"]]
		f.mu.Unlock()
		if !known {
			writeJSON(w, 404, map[string]any{"error": map[string]string{"code": "not_found", "field": "plan_id", "message": "plan not found or expired"}})
			return
		}
		writeJSON(w, 202, map[string]string{"id": "i-new", "status": "Pending", "operation_id": "op-9"})
	case r.Method == "DELETE":
		f.mu.Lock()
		f.deleted = append(f.deleted, strings.TrimPrefix(r.URL.Path, "/v1/instances/"))
		f.mu.Unlock()
		writeJSON(w, 202, map[string]string{"id": "i-1", "status": "Deleting", "operation_id": "op-d"})
	case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/reboot"):
		f.mu.Lock()
		f.rebooted = append(f.rebooted, "x")
		f.mu.Unlock()
		writeJSON(w, 202, map[string]string{"id": "i-1", "operation_id": "op-r"})
	default:
		http.NotFound(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func newTools(api *Client) *Tools {
	t := NewTools(api, 1000, 1000) // no rate limiting unless a test asks for it
	n := 0
	t.newID = func() string { n++; return "tok-" + string(rune('0'+n)) }
	return t
}

func resultText(r *mcp.CallToolResult) string {
	if r == nil || len(r.Content) == 0 {
		return ""
	}
	return r.Content[0].(*mcp.TextContent).Text
}

func TestCreateRequiresPlan(t *testing.T) {
	_, api := newFakeAPI(t)
	tools := newTools(api)

	_, _, err := tools.createInstance(context.Background(), nil, CreateInput{})
	if err == nil || !strings.Contains(err.Error(), "plan_instance") {
		t.Fatalf("create without a plan must say to plan first, got %v", err)
	}
	_, _, err = tools.createInstance(context.Background(), nil, CreateInput{PlanID: "made-up"})
	if err == nil || !strings.Contains(err.Error(), "not_found") {
		t.Fatalf("unknown plan must surface the API error, got %v", err)
	}
}

func TestPlanThenCreateUsesPlanAsIdempotencyKey(t *testing.T) {
	f, api := newFakeAPI(t)
	tools := newTools(api)

	res, _, err := tools.planInstance(context.Background(), nil, PlanInput{Label: "demo", ProvType: "bare_metal", InstanceType: "bm-gpu-8x", OSProfile: "ubuntu-24.04"})
	if err != nil {
		t.Fatal(err)
	}
	var plan Plan
	json.Unmarshal([]byte(resultText(res)), &plan)
	if plan.PlanID != "plan-1" {
		t.Fatalf("plan: %s", resultText(res))
	}

	res, _, err = tools.createInstance(context.Background(), nil, CreateInput{PlanID: plan.PlanID})
	if err != nil || !strings.Contains(resultText(res), "op-9") {
		t.Fatalf("create: %v %s", err, resultText(res))
	}
	if len(f.keys) != 1 || f.keys[0] != "plan-1" {
		t.Fatalf("the plan id must be the Idempotency-Key, got %v", f.keys)
	}
	if f.calls[0] != "plan_instance POST /v1/plans" || f.calls[1] != "create_instance POST /v1/instances" {
		t.Fatalf("tool names must reach the API for the audit log: %v", f.calls)
	}
}

func TestValidationErrorIsActionable(t *testing.T) {
	_, api := newFakeAPI(t)
	tools := newTools(api)

	_, _, err := tools.planInstance(context.Background(), nil, PlanInput{Label: "x", ProvType: "bare_metal", InstanceType: "large", OSProfile: "ubuntu-24.04"})
	if err == nil {
		t.Fatal("expected a validation error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "instance_type") || !strings.Contains(msg, "bm-gpu-8x") || !strings.Contains(msg, "you sent large") {
		t.Fatalf("error must name the field, the allowed values and what was sent: %q", msg)
	}
}

func TestDeleteIsTwoStep(t *testing.T) {
	f, api := newFakeAPI(t)
	tools := newTools(api)

	first, _, err := tools.deleteInstance(context.Background(), nil, ConfirmInput{ID: "i-1"})
	if err != nil || !strings.Contains(resultText(first), "confirmation_token=\"tok-1\"") {
		t.Fatalf("first call must return a token, got %v %q", err, resultText(first))
	}
	if len(f.deleted) != 0 {
		t.Fatal("nothing may be deleted before confirmation")
	}

	if _, _, err := tools.deleteInstance(context.Background(), nil, ConfirmInput{ID: "i-1", ConfirmationToken: "wrong"}); err == nil {
		t.Fatal("a wrong token must be rejected")
	}
	if _, _, err := tools.deleteInstance(context.Background(), nil, ConfirmInput{ID: "i-2", ConfirmationToken: "tok-1"}); err == nil {
		t.Fatal("a token issued for i-1 must not delete i-2")
	}
	if len(f.deleted) != 0 {
		t.Fatalf("rejected confirmations must not delete: %v", f.deleted)
	}

	// the misuse above consumed tok-1, so a fresh token is needed
	tools.deleteInstance(context.Background(), nil, ConfirmInput{ID: "i-1"})
	second, _, err := tools.deleteInstance(context.Background(), nil, ConfirmInput{ID: "i-1", ConfirmationToken: "tok-2"})
	if err != nil || !strings.Contains(resultText(second), "op-d") {
		t.Fatalf("confirmed delete: %v %q", err, resultText(second))
	}
	if len(f.deleted) != 1 || f.deleted[0] != "i-1" {
		t.Fatalf("deleted=%v", f.deleted)
	}
	if _, _, err := tools.deleteInstance(context.Background(), nil, ConfirmInput{ID: "i-1", ConfirmationToken: "tok-2"}); err == nil {
		t.Fatal("a token must be single-use")
	}
}

func TestConfirmationExpires(t *testing.T) {
	_, api := newFakeAPI(t)
	tools := newTools(api)
	start := time.Now()
	tools.now = func() time.Time { return start }

	tools.rebootInstance(context.Background(), nil, ConfirmInput{ID: "i-1"})
	tools.now = func() time.Time { return start.Add(confirmTTL + time.Second) }
	if _, _, err := tools.rebootInstance(context.Background(), nil, ConfirmInput{ID: "i-1", ConfirmationToken: "tok-1"}); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expected an expiry error, got %v", err)
	}
}

func TestReadToolsOnlyRead(t *testing.T) {
	f, api := newFakeAPI(t)
	tools := newTools(api)

	tools.listInstances(context.Background(), nil, struct{}{})
	tools.getInstance(context.Background(), nil, GetInstanceInput{ID: "i-1"})
	tools.getOperation(context.Background(), nil, GetOperationInput{ID: "op-1"})
	for _, c := range f.calls {
		if !strings.Contains(c, " GET ") {
			t.Fatalf("read tool made a non-GET call: %s", c)
		}
	}
	if len(f.deleted)+len(f.rebooted)+len(f.keys) != 0 {
		t.Fatal("read tools must not mutate")
	}
}

func TestRateLimit(t *testing.T) {
	_, api := newFakeAPI(t)
	tools := NewTools(api, 1, 2) // burst of two, then one per second
	for i := 0; i < 2; i++ {
		if _, _, err := tools.listInstances(context.Background(), nil, struct{}{}); err != nil {
			t.Fatalf("call %d within burst: %v", i, err)
		}
	}
	if _, _, err := tools.listInstances(context.Background(), nil, struct{}{}); err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Fatalf("third call must be rate limited, got %v", err)
	}
}

func TestToolsRegisterWithSchemas(t *testing.T) {
	_, api := newFakeAPI(t)
	server := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "0"}, nil)
	newTools(api).Register(server) // panics if any schema is invalid
	s := planSchema()
	if len(s.Properties["prov_type"].Enum) != 2 || len(s.Properties["instance_type"].Enum) != 3 {
		t.Fatalf("enumerations missing from the plan schema: %+v", s.Properties)
	}
}
