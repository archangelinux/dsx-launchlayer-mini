package main

import (
	"context"
	"log"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/agent"
)

// exposes launchlayer-mini to an AI agent over MCP on stdin and stdout
// configuration comes from the environment, which claude mcp add passes through
func main() {
	tokens := &agent.ClientCredentials{
		TokenURL:     os.Getenv("OIDC_ISSUER") + "/protocol/openid-connect/token",
		ClientID:     "launchlayer-agent",
		ClientSecret: os.Getenv("LAUNCHLAYER_AGENT_CLIENT_SECRET"),
	}
	api := agent.NewClient(os.Getenv("LAUNCHLAYER_URL"), tokens)
	tools := agent.NewTools(api, 1, 5) // one call per second, bursts of five

	server := mcp.NewServer(&mcp.Implementation{Name: "launchlayer", Version: "0.1.0"}, nil)
	tools.Register(server)
	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Fatal(err)
	}
}
