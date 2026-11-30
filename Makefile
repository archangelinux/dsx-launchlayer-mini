# Load .env into the environment for every target.
ifneq (,$(wildcard .env))
include .env
export
endif

.PHONY: run test integration token mcp

run:
	go run ./cmd/launchlayer-mini

test:
	go test -race ./...

# needs Postgres, Keycloak and nico-sim running and secrets in .env
integration:
	go test -race -count=1 -tags integration ./... -run 'Test' -v

# Print an access token for the a sample client
token:
	@curl -s -X POST $(OIDC_ISSUER)/protocol/openid-connect/token \
		-d grant_type=client_credentials -d client_id=orange-org \
		-d client_secret=$(ORANGE_ORG_CLIENT_SECRET) | python3 -c 'import sys,json;print(json.load(sys.stdin)["access_token"])'

# build the MCP server binary that claude mcp add points at
mcp:
	go build -o bin/launchlayer-mcp ./cmd/launchlayer-mcp
