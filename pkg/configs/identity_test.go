package configs

import (
	"strings"
	"testing"

	"github.com/metal-toolbox/hollow-toolbox/ginjwt"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func authFor(issuer, audience string, enabled bool) Auth {
	return Auth{
		AuthConfig: ginjwt.AuthConfig{Enabled: true, Issuer: issuer, Audience: audience},
		Identity:   IdentityConfig{Enabled: enabled},
	}
}

func TestAuthConfigsIdentity(t *testing.T) {
	tests := []struct {
		name          string
		auths         AuthConfigs
		wantIssuers   []string
		wantPrimary   string
		wantPrimaryOK bool
		wantErr       error
	}{
		{
			name:        "no providers",
			auths:       nil,
			wantIssuers: []string{},
			wantErr:     ErrNoIdentityProvider,
		},
		{
			name: "no provider flagged",
			auths: []Auth{
				authFor("https://hydra", "api", false),
				authFor("https://okta", "api", false),
			},
			wantIssuers: []string{},
			wantErr:     ErrNoIdentityProvider,
		},
		{
			name: "one provider flagged",
			auths: []Auth{
				authFor("https://okta", "api", true),
			},
			wantIssuers:   []string{"https://okta"},
			wantPrimary:   "https://okta",
			wantPrimaryOK: true,
		},
		{
			name: "two providers flagged in config order",
			auths: []Auth{
				authFor("https://okta", "api", true),
				authFor("https://ping", "api", true),
			},
			wantIssuers:   []string{"https://okta", "https://ping"},
			wantPrimary:   "https://okta",
			wantPrimaryOK: true,
		},
		{
			name: "unflagged providers before the first flagged one",
			auths: []Auth{
				authFor("https://hydra", "api", false),
				authFor("https://sts", "api", false),
				authFor("https://ping", "api", true),
				authFor("https://okta", "api", true),
			},
			wantIssuers:   []string{"https://ping", "https://okta"},
			wantPrimary:   "https://ping",
			wantPrimaryOK: true,
		},
		{
			name: "same issuer flagged on two audiences counts once",
			auths: []Auth{
				authFor("https://okta", "api://default", true),
				authFor("https://okta", "wif", true),
			},
			wantIssuers:   []string{"https://okta"},
			wantPrimary:   "https://okta",
			wantPrimaryOK: true,
		},
		{
			name: "same issuer flagged on one audience only",
			auths: []Auth{
				authFor("https://okta", "web", false),
				authFor("https://okta", "cli", true),
			},
			wantIssuers:   []string{"https://okta"},
			wantPrimary:   "https://okta",
			wantPrimaryOK: true,
			wantErr:       ErrConflictingIdentityConfig,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantIssuers, tt.auths.IdentityIssuers())

			primary, ok := tt.auths.PrimaryIdentityIssuer()
			assert.Equal(t, tt.wantPrimary, primary)
			assert.Equal(t, tt.wantPrimaryOK, ok)

			assert.ErrorIs(t, tt.auths.Validate(), tt.wantErr)
		})
	}
}

func TestAuthConfigsIssuers(t *testing.T) {
	tests := []struct {
		name  string
		auths AuthConfigs
		want  []string
	}{
		{name: "no providers", auths: nil, want: []string{}},
		{
			name: "every provider in config order, flagged or not",
			auths: AuthConfigs{
				authFor("https://hydra", "api", false),
				authFor("https://okta", "api", true),
			},
			want: []string{"https://hydra", "https://okta"},
		},
		{
			name: "an issuer shared by two audiences counts once",
			auths: AuthConfigs{
				authFor("https://okta", "web", true),
				authFor("https://hydra", "api", false),
				authFor("https://okta", "cli", true),
			},
			want: []string{"https://okta", "https://hydra"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.auths.Issuers())
		})
	}
}

func TestGetAuthFromFlags_identity(t *testing.T) {
	// The user and wif entries share an issuer; the identity block of one must
	// not bleed onto the other.
	const cfg = `
oidc:
  - name: hydra
    enabled: true
    audience: api
    issuer: https://hydra
    jwksuri: https://hydra/jwks
  - name: okta user
    enabled: true
    audience: api://default
    issuer: https://okta
    jwksuri: https://okta/jwks
    identity:
      enabled: true
  - name: okta wif
    enabled: true
    audience: wif
    issuer: https://okta
    jwksuri: https://okta/jwks
  - name: ping
    enabled: true
    audience: api
    issuer: https://ping
    jwksuri: https://ping/jwks
    identity:
      enabled: true
`

	v := viper.New()
	v.SetConfigType("yaml")
	require.NoError(t, v.ReadConfig(strings.NewReader(cfg)))

	auths, err := GetAuthFromFlags(v)
	require.NoError(t, err)
	require.Len(t, auths, 4)

	assert.Equal(t, IdentityConfig{}, auths[0].Identity)

	assert.Equal(t, IdentityConfig{Enabled: true}, auths[1].Identity)

	assert.Equal(t, IdentityConfig{}, auths[2].Identity)

	assert.Equal(t, IdentityConfig{Enabled: true}, auths[3].Identity)
}

func TestAuthConfigsByIssuer(t *testing.T) {
	okta := authFor("https://okta", "web", true)
	oktaCLI := authFor("https://okta", "cli", false)
	hydra := authFor("https://hydra", "api", false)

	tests := []struct {
		name  string
		auths AuthConfigs
		want  map[string]Auth
	}{
		{name: "no providers", auths: nil, want: map[string]Auth{}},
		{
			name:  "the first provider of an issuer stands for it",
			auths: AuthConfigs{okta, hydra, oktaCLI},
			want:  map[string]Auth{"https://okta": okta, "https://hydra": hydra},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.auths.ByIssuer())
		})
	}
}
