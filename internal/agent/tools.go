package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/time/rate"
)

const confirmTTL = 5 * time.Minute

// the MCP tools, their guardrails, and the API client they call
type Tools struct {
	api     *Client
	limiter *rate.Limiter
	mu      sync.Mutex
	confirm map[string]confirmation // token -> what it authorises
	newID   func() string
	now     func() time.Time
}

type confirmation struct {
	action, instanceID string
	expires            time.Time
}

// refill per second and burst bound how fast the agent may call tools
func NewTools(api *Client, rps float64, burst int) *Tools {
	return &Tools{
		api:     api,
		limiter: rate.NewLimiter(rate.Limit(rps), burst),
		confirm: map[string]confirmation{},
		newID:   func() string { return fmt.Sprintf("%d", time.Now().UnixNano()) },
		now:     time.Now,
	}
}

type GetInstanceInput struct {
	ID string `json:"id" jsonschema:"the instance id"`
}

type GetOperationInput struct {
	ID string `json:"id" jsonschema:"the operation id returned by create_instance, delete_instance or reboot_instance"`
}

type PlanInput struct {
	Label        string `json:"label" jsonschema:"a name for the instance"`
	ProvType     string `json:"prov_type" jsonschema:"bare_metal for a whole physical server or vm for a virtual machine"`
	InstanceType string `json:"instance_type" jsonschema:"bm-gpu-8x for bare_metal; vm-small or vm-medium for vm"`
	OSProfile    string `json:"os_profile" jsonschema:"operating system image, for example ubuntu-24.04"`
}

type CreateInput struct {
	PlanID string `json:"plan_id" jsonschema:"the plan_id returned by plan_instance; plans expire after five minutes"`
}

type ConfirmInput struct {
	ID                string `json:"id" jsonschema:"the instance id"`
	ConfirmationToken string `json:"confirmation_token,omitempty" jsonschema:"omit on the first call; the tool returns a token, and a second call with it performs the action"`
}

// registers every tool on the server
func (t *Tools) Register(server *mcp.Server) {
	mcp.AddTool(server, &mcp.Tool{Name: "list_instances", Description: "List the organization's instances with their status, type and IP."}, t.listInstances)
	mcp.AddTool(server, &mcp.Tool{Name: "get_instance", Description: "Get one instance by id."}, t.getInstance)
	mcp.AddTool(server, &mcp.Tool{Name: "get_operation", Description: "Get the state of a create, delete or reboot operation: its current step, attempts and last error."}, t.getOperation)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "plan_instance",
		Description: "Validate an instance request and reserve its quota slot for five minutes without creating anything. Returns a plan_id to pass to create_instance. Always plan before creating; a plan that is never executed releases its slot when it expires.",
		InputSchema: planSchema(),
	}, t.planInstance)
	mcp.AddTool(server, &mcp.Tool{Name: "create_instance", Description: "Create the instance described by a plan_id from plan_instance. Returns the instance and an operation_id to poll with get_operation."}, t.createInstance)
	mcp.AddTool(server, &mcp.Tool{Name: "delete_instance", Description: "Delete one instance. The first call returns a confirmation_token; call again with it to delete. There is no bulk delete."}, t.deleteInstance)
	mcp.AddTool(server, &mcp.Tool{Name: "reboot_instance", Description: "Reboot one Ready instance. The first call returns a confirmation_token; call again with it to reboot."}, t.rebootInstance)
}

// the inferred schema with enumerations on the two catalog fields
func planSchema() *jsonschema.Schema {
	s, err := jsonschema.For[PlanInput](nil)
	if err != nil {
		panic(err)
	}
	s.Properties["prov_type"].Enum = []any{"bare_metal", "vm"}
	s.Properties["instance_type"].Enum = []any{"bm-gpu-8x", "vm-small", "vm-medium"}
	return s
}

func (t *Tools) allow() error {
	if !t.limiter.Allow() {
		return errors.New("rate limit exceeded; wait a second and retry")
	}
	return nil
}

func text(v json.RawMessage) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(v)}}}
}

func (t *Tools) listInstances(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	if err := t.allow(); err != nil {
		return nil, nil, err
	}
	out, err := t.api.ListInstances(ctx)
	if err != nil {
		return nil, nil, err
	}
	return text(out), nil, nil
}

func (t *Tools) getInstance(ctx context.Context, _ *mcp.CallToolRequest, in GetInstanceInput) (*mcp.CallToolResult, any, error) {
	if err := t.allow(); err != nil {
		return nil, nil, err
	}
	out, err := t.api.GetInstance(ctx, in.ID)
	if err != nil {
		return nil, nil, err
	}
	return text(out), nil, nil
}

func (t *Tools) getOperation(ctx context.Context, _ *mcp.CallToolRequest, in GetOperationInput) (*mcp.CallToolResult, any, error) {
	if err := t.allow(); err != nil {
		return nil, nil, err
	}
	out, err := t.api.GetOperation(ctx, in.ID)
	if err != nil {
		return nil, nil, err
	}
	return text(out), nil, nil
}

func (t *Tools) planInstance(ctx context.Context, _ *mcp.CallToolRequest, in PlanInput) (*mcp.CallToolResult, any, error) {
	if err := t.allow(); err != nil {
		return nil, nil, err
	}
	plan, err := t.api.Plan(ctx, in)
	if err != nil {
		return nil, nil, err
	}
	raw, _ := json.Marshal(plan)
	return text(raw), nil, nil
}

func (t *Tools) createInstance(ctx context.Context, _ *mcp.CallToolRequest, in CreateInput) (*mcp.CallToolResult, any, error) {
	if err := t.allow(); err != nil {
		return nil, nil, err
	}
	if in.PlanID == "" {
		return nil, nil, errors.New("plan_id is required; call plan_instance first and pass the plan_id it returns")
	}
	out, err := t.api.CreateFromPlan(ctx, in.PlanID)
	if err != nil {
		return nil, nil, err
	}
	return text(out), nil, nil
}

func (t *Tools) deleteInstance(ctx context.Context, _ *mcp.CallToolRequest, in ConfirmInput) (*mcp.CallToolResult, any, error) {
	return t.confirmed(ctx, "delete", in, t.api.Delete)
}

func (t *Tools) rebootInstance(ctx context.Context, _ *mcp.CallToolRequest, in ConfirmInput) (*mcp.CallToolResult, any, error) {
	return t.confirmed(ctx, "reboot", in, t.api.Reboot)
}

// the two-step guard: the first call issues a token bound to one action on one instance, the second call spends it
func (t *Tools) confirmed(ctx context.Context, action string, in ConfirmInput, do func(context.Context, string) (json.RawMessage, error)) (*mcp.CallToolResult, any, error) {
	if err := t.allow(); err != nil {
		return nil, nil, err
	}
	if in.ID == "" {
		return nil, nil, errors.New("id is required")
	}
	if in.ConfirmationToken == "" {
		token := t.issue(action, in.ID)
		msg := fmt.Sprintf("Confirmation required to %s instance %s. Call %s_instance again with confirmation_token=%q within five minutes. The token is valid only for this instance.", action, in.ID, action, token)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: msg}}}, nil, nil
	}
	if err := t.spend(in.ConfirmationToken, action, in.ID); err != nil {
		return nil, nil, err
	}
	out, err := do(ctx, in.ID)
	if err != nil {
		return nil, nil, err
	}
	return text(out), nil, nil
}

func (t *Tools) issue(action, instanceID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	token := t.newID()
	t.confirm[token] = confirmation{action: action, instanceID: instanceID, expires: t.now().Add(confirmTTL)}
	return token
}

func (t *Tools) spend(token, action, instanceID string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	c, ok := t.confirm[token]
	delete(t.confirm, token)
	switch {
	case !ok:
		return errors.New("confirmation_token not recognised; call without it to get a new one")
	case t.now().After(c.expires):
		return errors.New("confirmation_token expired; call without it to get a new one")
	case c.action != action || c.instanceID != instanceID:
		return fmt.Errorf("confirmation_token was issued for %s of instance %s, not %s of %s", c.action, c.instanceID, action, instanceID)
	}
	return nil
}
