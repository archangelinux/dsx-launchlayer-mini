//go:build integration

// end-to-end checks against Postgres and Keycloak, configured by .env
// run with: make integration
package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/api"
	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
)

type env struct {
	server *httptest.Server
	db     *store.Postgres
	orange string // bearer token
	lemon  string
}

// builds the router against Postgres and Keycloak and resets the instances table
func setup(t *testing.T) *env {
	t.Helper()
	for _, k := range []string{"DATABASE_URL", "OIDC_ISSUER", "ORANGE_ORG_CLIENT_SECRET", "LEMON_LABS_CLIENT_SECRET"} {
		if os.Getenv(k) == "" {
			t.Skipf("%s not set; run with make integration", k)
		}
	}
	ctx := context.Background()

	db, err := store.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.TruncateInstances(ctx); err != nil {
		t.Fatal(err)
	}

	verifier, err := api.NewOIDCVerifier(ctx, os.Getenv("OIDC_ISSUER"))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.NewRouter(api.NewHandler(db, db, db), verifier, db, db))
	t.Cleanup(func() {
		server.Close()
		db.TruncateInstances(context.Background()) // leave nothing for a running engine to provision
		db.Close()
	})

	return &env{
		server: server,
		db:     db,
		orange: token(t, "orange-org", os.Getenv("ORANGE_ORG_CLIENT_SECRET")),
		lemon:  token(t, "lemon-labs", os.Getenv("LEMON_LABS_CLIENT_SECRET")),
	}
}

// fetches a client credentials token from Keycloak
func token(t *testing.T, clientID, secret string) string {
	t.Helper()
	resp, err := http.PostForm(os.Getenv("OIDC_ISSUER")+"/protocol/openid-connect/token", url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {clientID},
		"client_secret": {secret},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.AccessToken == "" {
		t.Fatalf("no token for %s: status %d", clientID, resp.StatusCode)
	}
	return body.AccessToken
}

const validBody = `{"label":"demo","prov_type":"bare_metal","instance_type":"bm-gpu-8x","os_profile":"ubuntu-24.04"}`

// sends a request to the test server and returns the status and decoded JSON body
func (e *env) do(t *testing.T, method, path, bearer, key, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, e.server.URL+path, strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// a repeated idempotency key returns the instance created the first time
func TestIdempotentCreate(t *testing.T) {
	e := setup(t)

	status, first := e.do(t, "POST", "/v1/instances", e.orange, "k1", validBody)
	if status != 202 {
		t.Fatalf("first create: %d %v", status, first)
	}
	status, second := e.do(t, "POST", "/v1/instances", e.orange, "k1", validBody)
	if status != 200 || second["id"] != first["id"] {
		t.Fatalf("retry: %d id=%v want 200 id=%v", status, second["id"], first["id"])
	}
	_, list := e.do(t, "GET", "/v1/instances", e.orange, "", "")
	if n := len(list["instances"].([]any)); n != 1 {
		t.Fatalf("expected 1 instance, got %d", n)
	}
}

// the organization is resolved from the verified token
func TestAuthentication(t *testing.T) {
	e := setup(t)

	if status, _ := e.do(t, "GET", "/v1/instances", "", "", ""); status != 401 {
		t.Fatalf("no token: %d want 401", status)
	}
	if status, _ := e.do(t, "GET", "/v1/instances", e.orange+"x", "", ""); status != 401 {
		t.Fatalf("tampered token: %d want 401", status)
	}

	status, created := e.do(t, "POST", "/v1/instances", e.orange, "k1", validBody)
	if status != 202 {
		t.Fatalf("create: %d %v", status, created)
	}
	org, err := e.db.GetOrgByClientID(context.Background(), "orange-org")
	if err != nil {
		t.Fatal(err)
	}
	if created["org_id"] != org.ID {
		t.Fatalf("org_id = %v, want orange's UUID %s", created["org_id"], org.ID)
	}
}

// every query is scoped to the caller's organization
func TestOrgIsolation(t *testing.T) {
	e := setup(t)

	_, created := e.do(t, "POST", "/v1/instances", e.orange, "k1", validBody)
	id := created["id"].(string)

	if status, _ := e.do(t, "GET", "/v1/instances/"+id, e.lemon, "", ""); status != 404 {
		t.Fatalf("lemon reads orange's instance: %d want 404", status)
	}
	if status, _ := e.do(t, "DELETE", "/v1/instances/"+id, e.lemon, "", ""); status != 404 {
		t.Fatalf("lemon deletes orange's instance: %d want 404", status)
	}
	if status, _ := e.do(t, "GET", "/v1/instances/"+id, e.orange, "", ""); status != 200 {
		t.Fatalf("orange reads own instance: %d want 200", status)
	}
}

// quota is enforced per organization and per type inside the create transaction
func TestQuota(t *testing.T) {
	e := setup(t)

	for _, key := range []string{"k1", "k2"} {
		if status, body := e.do(t, "POST", "/v1/instances", e.orange, key, validBody); status != 202 {
			t.Fatalf("create %s: %d %v", key, status, body)
		}
	}
	status, body := e.do(t, "POST", "/v1/instances", e.orange, "k3", validBody)
	if status != 403 {
		t.Fatalf("third bare_metal: %d %v, want 403", status, body)
	}
	if status, _ := e.do(t, "POST", "/v1/instances", e.orange, "k1", validBody); status != 200 {
		t.Fatalf("retry at quota: %d want 200", status)
	}
	vm := `{"label":"v","prov_type":"vm","instance_type":"vm-small","os_profile":"ubuntu-24.04"}`
	if status, _ := e.do(t, "POST", "/v1/instances", e.orange, "k4", vm); status != 202 {
		t.Fatalf("vm while bare_metal at quota: %d want 202", status)
	}
	if status, _ := e.do(t, "POST", "/v1/instances", e.lemon, "k1", validBody); status != 202 {
		t.Fatalf("lemon unaffected by orange's quota: %d want 202", status)
	}
}

// plans take quota under the organization lock, so concurrent plans cannot all promise the same slot
func TestPlanReservesQuota(t *testing.T) {
	e := setup(t)

	var mu sync.Mutex
	var plans []string
	refused := 0
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, body := e.do(t, "POST", "/v1/plans", e.orange, "", validBody)
			mu.Lock()
			defer mu.Unlock()
			switch status {
			case 201:
				plans = append(plans, body["plan_id"].(string))
			case 403:
				refused++
			default:
				t.Errorf("plan: %d %v", status, body)
			}
		}()
	}
	wg.Wait()
	if len(plans) != 2 || refused != 3 {
		t.Fatalf("5 concurrent plans with quota 2: %d accepted, %d refused", len(plans), refused)
	}

	if status, _ := e.do(t, "POST", "/v1/instances", e.orange, "k1", validBody); status != 403 {
		t.Fatalf("direct create while plans hold the quota: %d want 403", status)
	}
	if status, body := e.do(t, "POST", "/v1/instances", e.orange, plans[0], `{"plan_id":"`+plans[0]+`"}`); status != 202 {
		t.Fatalf("create from first plan: %d %v", status, body)
	}
	if status, _ := e.do(t, "POST", "/v1/plans", e.orange, "", validBody); status != 403 {
		t.Fatalf("plan with one instance and one plan outstanding: %d want 403", status)
	}
	if status, body := e.do(t, "POST", "/v1/instances", e.orange, plans[1], `{"plan_id":"`+plans[1]+`"}`); status != 202 {
		t.Fatalf("create from second plan: %d %v", status, body)
	}
	if status, _ := e.do(t, "POST", "/v1/instances", e.orange, plans[0], `{"plan_id":"`+plans[0]+`"}`); status != 200 {
		t.Fatalf("retrying an executed plan: %d want 200", status)
	}
	if status, _ := e.do(t, "POST", "/v1/plans", e.lemon, "", validBody); status != 201 {
		t.Fatalf("lemon unaffected by orange's plans: %d want 201", status)
	}
}
