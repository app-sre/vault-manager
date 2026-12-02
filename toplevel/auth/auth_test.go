package auth

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// reading auth/<mount>/config on a jwt auth method returns an empty string for
// every unset string attribute (the plugin always includes them in the
// response), so a graphql-assigned nil for an attribute not included in the
// definition must be mapped to "" or the config is rewritten on every
// reconcile.

func TestUpdateOptionalJwtDefaults(t *testing.T) {
	entries := []entry{
		{
			Path: "jwt/",
			Type: "jwt",
			Settings: map[string]map[string]interface{}{
				"config": {
					"_type":              "jwt",
					"default_role":       nil,
					"oidc_discovery_url": nil,
					"jwks_url":           nil,
					"bound_issuer":       "https://gitlab.example.com",
				},
			},
		},
	}

	updateOptionalJwtDefaults(entries)

	cfg := entries[0].Settings["config"]
	require.Equal(t, "", cfg["default_role"])
	require.Equal(t, "", cfg["oidc_discovery_url"])
	require.Equal(t, "", cfg["jwks_url"])
	// explicitly set attributes are untouched
	require.Equal(t, "https://gitlab.example.com", cfg["bound_issuer"])
}

func TestUpdateOptionalJwtDefaultsNonJwtUntouched(t *testing.T) {
	entries := []entry{
		{
			Path: "oidc/",
			Type: "oidc",
			Settings: map[string]map[string]interface{}{
				"config": {
					"_type":              "oidc",
					"default_role":       nil,
					"oidc_discovery_url": "https://provider.example.com",
				},
			},
		},
	}

	updateOptionalJwtDefaults(entries)

	cfg := entries[0].Settings["config"]
	require.Nil(t, cfg["default_role"])
	require.Equal(t, "https://provider.example.com", cfg["oidc_discovery_url"])
}
