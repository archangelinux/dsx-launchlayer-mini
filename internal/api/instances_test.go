package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
	"github.com/archangelinux/dsx-launchlayer-mini/internal/store/storetest"
)

// treats the token string as the client ID so tests send "Bearer orange-org" without Keycloak
type fakeVerifier struct{}

func (fakeVerifier) ClientID(_ context.Context, raw string) (string, error) {
	if raw == "bad" {
		return "", errors.New("signature invalid")
	}
	return raw, nil
}

var testOrgs = []store.Organization{
	{ID: "org-1", Name: "Orange Org", ClientID: "orange-org", BMQuota: 2, VMQuota: 3},
	{ID: "org-2", Name: "Lemon Labs", ClientID: "lemon-labs", BMQuota: 2, VMQuota: 3},
}

func newTestRouter() http.Handler {
	mem := storetest.NewMemory(testOrgs...)
	return NewRouter(NewHandler(mem, mem), fakeVerifier{}, mem)
}

const validBody = `{"label":"demo","prov_type":"bare_metal","instance_type":"bm-gpu-8x","os_profile":"ubuntu-24.04"}`

// runs one request through the router and returns the recorded response
func do(router http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func orange(key string) map[string]string {
	return map[string]string{"Authorization": "Bearer orange-org", "Idempotency-Key": key}
}

func TestCreateValidation(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		headers map[string]string
		want    int
		field   string
	}{
		{"valid", validBody, orange("k1"), 202, ""},
		{"missing label", `{"prov_type":"vm","instance_type":"vm-small"}`, orange("k2"), 400, "label"},
		{"missing os_profile", `{"label":"x","prov_type":"vm","instance_type":"vm-small"}`, orange("k8"), 400, "os_profile"},
		{"bad prov_type", `{"label":"x","prov_type":"large","instance_type":"bm-gpu-8x","os_profile":"ubuntu-24.04"}`, orange("k3"), 400, "prov_type"},
		{"instance_type for wrong prov_type", `{"label":"x","prov_type":"vm","instance_type":"bm-gpu-8x","os_profile":"ubuntu-24.04"}`, orange("k4"), 400, "instance_type"},
		{"unknown field", `{"label":"x","prov_type":"vm","instance_type":"vm-small","os_profile":"ubuntu-24.04","size":"big"}`, orange("k5"), 400, ""},
		{"malformed json", `{"label":`, orange("k6"), 400, ""},
		{"missing idempotency key", validBody, map[string]string{"Authorization": "Bearer orange-org"}, 400, "Idempotency-Key"},
		{"missing token", validBody, map[string]string{"Idempotency-Key": "k7"}, 401, ""},
		{"invalid token", validBody, map[string]string{"Authorization": "Bearer bad", "Idempotency-Key": "k7"}, 401, ""},
		{"unknown client", validBody, map[string]string{"Authorization": "Bearer nobody", "Idempotency-Key": "k7"}, 401, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := do(newTestRouter(), "POST", "/v1/instances", c.body, c.headers)
			if rec.Code != c.want {
				t.Fatalf("status = %d, want %d; body: %s", rec.Code, c.want, rec.Body.String())
			}
			if c.field == "" {
				return
			}
			var resp struct{ Error APIError }
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("response is not an APIError: %v", err)
			}
			if resp.Error.Field != c.field {
				t.Fatalf("error.field = %q, want %q", resp.Error.Field, c.field)
			}
		})
	}
}

func TestCreateIsIdempotent(t *testing.T) {
	router := newTestRouter()

	first := do(router, "POST", "/v1/instances", validBody, orange("same-key"))
	if first.Code != 202 {
		t.Fatalf("first create: status = %d", first.Code)
	}
	second := do(router, "POST", "/v1/instances", validBody, orange("same-key"))
	if second.Code != 200 {
		t.Fatalf("second create: status = %d, want 200", second.Code)
	}

	var a, b store.Instance
	json.Unmarshal(first.Body.Bytes(), &a)
	json.Unmarshal(second.Body.Bytes(), &b)
	if a.ID == "" || a.ID != b.ID {
		t.Fatalf("ids differ: %q vs %q", a.ID, b.ID)
	}

	list := do(router, "GET", "/v1/instances", "", orange(""))
	var listed struct{ Instances []store.Instance }
	json.Unmarshal(list.Body.Bytes(), &listed)
	if len(listed.Instances) != 1 {
		t.Fatalf("expected 1 instance after a retried create, got %d", len(listed.Instances))
	}
}

func TestOrgIsolation(t *testing.T) {
	router := newTestRouter()

	created := do(router, "POST", "/v1/instances", validBody, orange("k1"))
	var in store.Instance
	json.Unmarshal(created.Body.Bytes(), &in)

	lemon := map[string]string{"Authorization": "Bearer lemon-labs"}
	if rec := do(router, "GET", "/v1/instances/"+in.ID, "", lemon); rec.Code != 404 {
		t.Fatalf("lemon GET orange's instance: status = %d, want 404", rec.Code)
	}
	if rec := do(router, "DELETE", "/v1/instances/"+in.ID, "", lemon); rec.Code != 404 {
		t.Fatalf("lemon DELETE orange's instance: status = %d, want 404", rec.Code)
	}
	if rec := do(router, "GET", "/v1/instances/"+in.ID, "", orange("")); rec.Code != 200 {
		t.Fatalf("orange GET own instance: status = %d, want 200", rec.Code)
	}
}

func TestDelete(t *testing.T) {
	router := newTestRouter()

	created := do(router, "POST", "/v1/instances", validBody, orange("k1"))
	var in store.Instance
	json.Unmarshal(created.Body.Bytes(), &in)

	first := do(router, "DELETE", "/v1/instances/"+in.ID, "", orange(""))
	if first.Code != 202 {
		t.Fatalf("delete: status = %d, want 202", first.Code)
	}
	var resp struct {
		Status      store.Status `json:"status"`
		OperationID string       `json:"operation_id"`
	}
	json.Unmarshal(first.Body.Bytes(), &resp)
	if resp.Status != store.StatusDeleting || resp.OperationID == "" {
		t.Fatalf("delete response: %s", first.Body.String())
	}

	second := do(router, "DELETE", "/v1/instances/"+in.ID, "", orange(""))
	var again struct {
		OperationID string `json:"operation_id"`
	}
	json.Unmarshal(second.Body.Bytes(), &again)
	if second.Code != 202 || again.OperationID != resp.OperationID {
		t.Fatalf("repeated delete should return the same operation: %d %s", second.Code, second.Body.String())
	}

	if rec := do(router, "GET", "/v1/operations/"+resp.OperationID, "", orange("")); rec.Code != 200 {
		t.Fatalf("get operation: status = %d", rec.Code)
	}
	if rec := do(router, "GET", "/v1/operations/"+resp.OperationID, "", map[string]string{"Authorization": "Bearer lemon-labs"}); rec.Code != 404 {
		t.Fatalf("another org's operation: status = %d, want 404", rec.Code)
	}
}

func TestQuota(t *testing.T) {
	router := newTestRouter()

	for i, key := range []string{"k1", "k2"} {
		if rec := do(router, "POST", "/v1/instances", validBody, orange(key)); rec.Code != 202 {
			t.Fatalf("create %d: status = %d, want 202", i+1, rec.Code)
		}
	}
	over := do(router, "POST", "/v1/instances", validBody, orange("k3"))
	if over.Code != 403 {
		t.Fatalf("third bare_metal create: status = %d, want 403; body: %s", over.Code, over.Body.String())
	}

	retry := do(router, "POST", "/v1/instances", validBody, orange("k1"))
	if retry.Code != 200 {
		t.Fatalf("retry at quota: status = %d, want 200", retry.Code)
	}

	vm := `{"label":"v","prov_type":"vm","instance_type":"vm-small","os_profile":"ubuntu-24.04"}`
	if rec := do(router, "POST", "/v1/instances", vm, orange("k4")); rec.Code != 202 {
		t.Fatalf("vm create while bare_metal at quota: status = %d, want 202", rec.Code)
	}
	if rec := do(router, "POST", "/v1/instances", validBody, orange("k5")); rec.Code != 403 {
		t.Fatalf("second organization's quota should not share: status = %d", rec.Code)
	}
	if rec := do(router, "POST", "/v1/instances", validBody, map[string]string{"Authorization": "Bearer lemon-labs", "Idempotency-Key": "k1"}); rec.Code != 202 {
		t.Fatalf("lemon create: status = %d, want 202", rec.Code)
	}
}
