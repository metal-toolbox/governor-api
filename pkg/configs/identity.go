package configs

import (
	"fmt"
	"strings"
)

// IdentityConfig controls how a sign-in from this provider maps to a governor user.
type IdentityConfig struct {
	// Enabled marks a provider whose tokens identify governor users. At least one
	// provider must set it. The first enabled provider in the oidc list is the
	// primary identity provider. On the first sign-in of an unknown (issuer,
	// external ID), governor links it to the active or pending user with the
	// same email, or creates a user when none matches. Default false.
	Enabled bool `mapstructure:"enabled"`
}

// IdentityIssuers returns the issuers of every provider with Identity.Enabled,
// in config order. Providers that share an issuer and differ only by audience
// are one identity provider, so each issuer appears once.
func (auths AuthConfigs) IdentityIssuers() []string {
	issuers := []string{}
	seen := make(map[string]struct{}, len(auths))

	for _, a := range auths {
		if !a.Identity.Enabled {
			continue
		}

		if _, ok := seen[a.Issuer]; ok {
			continue
		}

		seen[a.Issuer] = struct{}{}
		issuers = append(issuers, a.Issuer)
	}

	return issuers
}

// Validate returns an error matching ErrConflictingIdentityConfig when
// providers that share an issuer have different identity settings, and
// ErrNoIdentityProvider when no provider has Identity.Enabled. The second
// error lists the configured issuers, so the operator can pick the one to flag.
func (auths AuthConfigs) Validate() error {
	if err := validateIssuerIdentity(auths); err != nil {
		return err
	}

	if len(auths.IdentityIssuers()) > 0 {
		return nil
	}

	issuers := auths.Issuers()
	if len(issuers) == 0 {
		return fmt.Errorf("%w (no oidc provider configured)", ErrNoIdentityProvider)
	}

	return fmt.Errorf("%w (configured issuers: %s)", ErrNoIdentityProvider, strings.Join(issuers, ", "))
}

// PrimaryIdentityIssuer returns the issuer of the first provider with
// Identity.Enabled. ok is false when no provider has it.
func (auths AuthConfigs) PrimaryIdentityIssuer() (issuer string, ok bool) {
	issuers := auths.IdentityIssuers()
	if len(issuers) == 0 {
		return "", false
	}

	return issuers[0], true
}

// validateIssuerIdentity returns ErrConflictingIdentityConfig, with the
// issuer, when two providers with the same issuer have different identity
// settings.
func validateIssuerIdentity(auths AuthConfigs) error {
	first := make(map[string]IdentityConfig, len(auths))

	for _, a := range auths {
		want, seen := first[a.Issuer]
		if !seen {
			first[a.Issuer] = a.Identity
			continue
		}

		if a.Identity != want {
			return fmt.Errorf("%w (issuer: %s)", ErrConflictingIdentityConfig, a.Issuer)
		}
	}

	return nil
}
