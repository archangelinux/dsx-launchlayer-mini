package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
)

// in-memory InstanceStore for testing handlers without Postgres
type memStore struct {
	mu    sync.Mutex
	items map[string]store.Instance
}

func newMemStore() *memStore {
	return &memStore{items: map[string]store.Instance{}}
}

func (m *memStore) CreateInstance(_ context.Context, in store.Instance) (store.Instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	used := 0
	for _, existing := range m.items {
		if existing.OrgID == in.OrgID && existing.IdempotencyKey == in.IdempotencyKey {
			return store.Instance{}, store.ErrDuplicateKey
		}
		if existing.OrgID == in.OrgID && existing.ProvType == in.ProvType && existing.Status != store.StatusFailed {
			used++
		}
	}
	quota := map[string]int{"bare_metal": 2, "vm": 3}[in.ProvType]
	if used >= quota {
		return store.Instance{}, store.ErrQuotaExceeded
	}
	m.items[in.ID] = in
	return in, nil
}

func (m *memStore) GetInstance(_ context.Context, org, id string) (store.Instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	in, ok := m.items[id]
	if !ok || in.OrgID != org {
		return store.Instance{}, store.ErrNotFound
	}
	return in, nil
}

func (m *memStore) GetInstanceByKey(_ context.Context, org, key string) (store.Instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, in := range m.items {
		if in.OrgID == org && in.IdempotencyKey == key {
			return in, nil
		}
	}
	return store.Instance{}, store.ErrNotFound
}

func (m *memStore) ListInstances(_ context.Context, org string) ([]store.Instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []store.Instance{}
	for _, in := range m.items {
		if in.OrgID == org {
			out = append(out, in)
		}
	}
	return out, nil
}

func (m *memStore) DeleteInstance(_ context.Context, org, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	in, ok := m.items[id]
	if !ok || in.OrgID != org {
		return store.ErrNotFound
	}
	delete(m.items, id)
	return nil
}

// treats the token string as the client ID so tests send "Bearer orange-org" without Keycloak
type fakeVerifier struct{}

func (fakeVerifier) ClientID(_ context.Context, raw string) (string, error) {
	if raw == "bad" {
		return "", errors.New("signature invalid")
	}
	return raw, nil
}

// holds the two seed organizations
type memOrgStore struct{ byClient map[string]store.Organization }

func newMemOrgStore() *memOrgStore {
	return &memOrgStore{byClient: map[string]store.Organization{
		"orange-org": {ID: "org-1", Name: "Orange Org", ClientID: "orange-org", BMQuota: 2, VMQuota: 3},
		"lemon-labs": {ID: "org-2", Name: "Lemon Labs", ClientID: "lemon-labs", BMQuota: 2, VMQuota: 3},
	}}
}

func (m *memOrgStore) GetOrgByClientID(_ context.Context, clientID string) (store.Organization, error) {
	o, ok := m.byClient[clientID]
	if !ok {
		return store.Organization{}, store.ErrNotFound
	}
	return o, nil
}

func newTestRouter() http.Handler {
	return NewRouter(NewHandler(newMemStore()), fakeVerifier{}, newMemOrgStore())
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

	if rec := do(router, "DELETE", "/v1/instances/"+in.ID, "", orange("")); rec.Code != 204 {
		t.Fatalf("delete: status = %d, want 204", rec.Code)
	}
	if rec := do(router, "GET", "/v1/instances/"+in.ID, "", orange("")); rec.Code != 404 {
		t.Fatalf("get after delete: status = %d, want 404", rec.Code)
	}
	if rec := do(router, "DELETE", "/v1/instances/"+in.ID, "", orange("")); rec.Code != 404 {
		t.Fatalf("second delete: status = %d, want 404", rec.Code)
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
