package v1alpha1

import (
	"testing"

	"github.com/metal-toolbox/hollow-toolbox/ginjwt"
	"github.com/stretchr/testify/assert"

	"github.com/metal-toolbox/governor-api/pkg/configs"
)

func TestRouterSetAuthConf(t *testing.T) {
	okta := configs.Auth{
		AuthConfig: ginjwt.AuthConfig{Issuer: "https://okta", Audience: "web"},
		Identity:   configs.IdentityConfig{Enabled: true},
	}
	oktaCLI := configs.Auth{AuthConfig: ginjwt.AuthConfig{Issuer: "https://okta", Audience: "cli"}}

	tests := []struct {
		name   string
		iss    string
		want   configs.Auth
		wantOK bool
	}{
		{name: "first provider of the issuer", iss: "https://okta", want: okta, wantOK: true},
		{name: "unknown issuer", iss: "https://ping", want: configs.Auth{}, wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &Router{}
			r.SetAuthConf(configs.AuthConfigs{okta, oktaCLI})

			got, ok := r.authForIssuer(tt.iss)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, configs.AuthConfigs{okta, oktaCLI}, r.AuthConf)
		})
	}
}

// TestRouterAuthForIssuerWithoutSetAuthConf covers a Router built as a struct
// literal, as an embedder outside this module may do: AuthConf is set but no
// issuer lookup was built, so authForIssuer has to scan it. Without the
// fallback every request fails with "unknown issuer".
func TestRouterAuthForIssuerWithoutSetAuthConf(t *testing.T) {
	okta := configs.Auth{
		AuthConfig: ginjwt.AuthConfig{Issuer: "https://okta", Audience: "web"},
		Identity:   configs.IdentityConfig{Enabled: true},
	}
	oktaCLI := configs.Auth{AuthConfig: ginjwt.AuthConfig{Issuer: "https://okta", Audience: "cli"}}

	r := &Router{AuthConf: configs.AuthConfigs{okta, oktaCLI}}
	assert.Nil(t, r.authByIssuer, "a struct literal builds no lookup")

	got, ok := r.authForIssuer("https://okta")
	assert.True(t, ok, "the provider is found without SetAuthConf")
	assert.Equal(t, okta, got, "the first entry of the issuer stands for it")

	_, ok = r.authForIssuer("https://ping")
	assert.False(t, ok, "an unconfigured issuer is still unknown")
}
