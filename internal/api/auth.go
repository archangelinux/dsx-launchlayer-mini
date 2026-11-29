package api

import (
	"context"
	"errors"

	"github.com/coreos/go-oidc/v3/oidc"
)

// checks a bearer token and returns the client ID it was issued to
type TokenVerifier interface {
	ClientID(ctx context.Context, rawToken string) (string, error)
}

// OpenID Connect protocol on OAuth2.0 verifies tokens against the Keycloak realm at the issuer URL
type OIDCVerifier struct {
	verifier *oidc.IDTokenVerifier
}

// fetches the realm's discovery document and signing keys once at startup
func NewOIDCVerifier(ctx context.Context, issuer string) (*OIDCVerifier, error) {
	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, err
	}
	// client credentials tokens carry aud=account rather than this API, so the audience check is skipped
	// the client is identified by the azp claim instead
	return &OIDCVerifier{verifier: provider.Verifier(&oidc.Config{SkipClientIDCheck: true})}, nil
}

func (v *OIDCVerifier) ClientID(ctx context.Context, rawToken string) (string, error) {
	token, err := v.verifier.Verify(ctx, rawToken)
	if err != nil {
		return "", err
	}
	var claims struct {
		AuthorizedParty string `json:"azp"`
	}
	if err := token.Claims(&claims); err != nil {
		return "", err
	}
	if claims.AuthorizedParty == "" {
		return "", errors.New("token has no azp claim")
	}
	return claims.AuthorizedParty, nil
}
