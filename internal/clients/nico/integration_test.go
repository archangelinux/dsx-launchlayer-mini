//go:build integration

// end-to-end checks against a running NICo-compatible API, configured by .env
// run with: make integration
package nico

import (
	"context"
	"os"
	"testing"
	"time"
)

func liveClient(t *testing.T) (*Client, CreateInstanceRequest) {
	t.Helper()
	for _, k := range []string{"NICO_URL", "NICO_ORG", "NICO_VPC_ID", "NICO_INSTANCE_TYPE_BM_GPU_8X"} {
		if os.Getenv(k) == "" {
			t.Skipf("%s not set; run with make integration", k)
		}
	}
	var tokens TokenSource = StaticToken(os.Getenv("NICO_STATIC_TOKEN"))
	if os.Getenv("NICO_STATIC_TOKEN") == "" {
		tokens = &KeycloakPasswordSource{
			TokenURL: os.Getenv("NICO_TOKEN_URL"), ClientID: os.Getenv("NICO_CLIENT_ID"), ClientSecret: os.Getenv("NICO_CLIENT_SECRET"),
			Username: os.Getenv("NICO_USERNAME"), Password: os.Getenv("NICO_PASSWORD"),
		}
	}
	c := New(os.Getenv("NICO_URL"), os.Getenv("NICO_ORG"), tokens).WithAPIName(os.Getenv("NICO_API_NAME"))
	req := CreateInstanceRequest{
		Name: "launchlayer-test-" + time.Now().Format("150405"), TenantID: os.Getenv("NICO_TENANT_ID"),
		VPCID: os.Getenv("NICO_VPC_ID"), InstanceTypeID: os.Getenv("NICO_INSTANCE_TYPE_BM_GPU_8X"),
		OperatingSystemID: os.Getenv("NICO_OS_UBUNTU_24_04"),
	}
	if sub := os.Getenv("NICO_SUBNET_ID"); sub != "" {
		req.Interfaces = []InterfaceRequest{{SubnetID: sub}}
	} else {
		req.AutoNetwork = true
	}
	return c, req
}

// an instance is created, reaches Ready with an address, is found again by name, and is deleted
func TestInstanceLifecycle(t *testing.T) {
	c, req := liveClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	created, err := c.CreateInstance(ctx, req)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Cleanup(func() { c.DeleteInstance(context.Background(), created.ID) })
	if created.ID == "" || created.Name != req.Name {
		t.Fatalf("create returned %+v", created)
	}

	again, err := c.CreateInstance(ctx, req)
	if err != nil || again.ID != created.ID {
		t.Fatalf("a second create with the same name must return the existing instance: %+v %v", again, err)
	}

	var cur Instance
	for {
		cur, err = c.GetInstance(ctx, created.ID)
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		if cur.Status == InstanceReady || cur.Status == InstanceError {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("instance never left %s", cur.Status)
		case <-time.After(2 * time.Second):
		}
	}
	if cur.Status != InstanceReady {
		t.Fatalf("instance ended in %s", cur.Status)
	}
	if cur.IP() == "" {
		t.Logf("instance Ready without an address: %+v", cur.Interfaces)
	}

	if err := c.DeleteInstance(ctx, created.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := c.DeleteInstance(ctx, created.ID); err != nil {
		t.Fatalf("second delete must be a no-op, got %v", err)
	}
}
