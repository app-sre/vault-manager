package auth

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Reading auth/<mount>/config on a jwt auth method returns an empty string
// for every unset string attribute and an empty list for every unset list
// attribute (the plugin always includes them in the response), so a
// graphql-assigned nil for an attribute not included in the definition must
// be mapped to those values or the config is rewritten on every reconcile.
//
// default_role and oidc_discovery_url are selected in the graphql query under
// aliases (they conflict with the oidc variant's non-nullable same-named
// fields), so they must also be mapped back to the Vault API field names.

func TestUpdateOptionalJwtDefaults(t *testing.T) {
	entries := []entry{
		{
			Path: "jwt/",
			Type: "jwt",
			Settings: map[string]map[string]interface{}{
				"config": {
					"_type":                  "jwt",
					"jwt_default_role":       nil,
					"jwt_oidc_discovery_url": "https://gitlab.example.com",
					"oidc_discovery_ca_pem":  nil,
					"jwks_url":               nil,
					"bound_issuer":           nil,
					"jwt_validation_pubkeys": nil,
				},
			},
		},
	}

	updateOptionalJwtDefaults(entries)

	cfg := entries[0].Settings["config"]
	// aliased fields are renamed to the Vault API names
	require.NotContains(t, cfg, "jwt_default_role")
	require.NotContains(t, cfg, "jwt_oidc_discovery_url")
	require.Equal(t, "", cfg["default_role"])
	require.Equal(t, "https://gitlab.example.com", cfg["oidc_discovery_url"])
	// omitted optional attributes get the values the Vault API reports
	require.Equal(t, "", cfg["oidc_discovery_ca_pem"])
	require.Equal(t, "", cfg["jwks_url"])
	require.Equal(t, "", cfg["bound_issuer"])
	require.Equal(t, []string{}, cfg["jwt_validation_pubkeys"])
}

func TestUpdateOptionalJwtDefaultsSetAlias(t *testing.T) {
	entries := []entry{
		{
			Path: "jwt/",
			Type: "jwt",
			Settings: map[string]map[string]interface{}{
				"config": {
					"_type":                  "jwt",
					"jwt_default_role":       "my-role",
					"jwt_validation_pubkeys": []interface{}{"-----BEGIN PUBLIC KEY-----"},
					"bound_issuer":           "https://gitlab.example.com",
				},
			},
		},
	}

	updateOptionalJwtDefaults(entries)

	cfg := entries[0].Settings["config"]
	require.Equal(t, "my-role", cfg["default_role"])
	// explicitly set attributes are untouched (pubkeys only get whitespace-trimmed)
	require.Equal(t, []string{"-----BEGIN PUBLIC KEY-----"}, cfg["jwt_validation_pubkeys"])
	require.Equal(t, "https://gitlab.example.com", cfg["bound_issuer"])
}

func TestUpdateOptionalJwtDefaultsPubkeyTrim(t *testing.T) {
	// Vault's API trims whitespace around every jwt_validation_pubkeys
	// element on write (comma-separated string slice semantics), so a PEM
	// declared in a YAML block scalar (trailing newline) must be trimmed in
	// the desired state or the config is rewritten on every reconcile
	entries := []entry{
		{
			Path: "jwt/",
			Type: "jwt",
			Settings: map[string]map[string]interface{}{
				"config": {
					"_type": "jwt",
					"jwt_validation_pubkeys": []interface{}{
						"-----BEGIN PUBLIC KEY-----\nabc\n-----END PUBLIC KEY-----\n",
						"  -----BEGIN PUBLIC KEY-----\ndef\n-----END PUBLIC KEY-----  ",
					},
				},
			},
		},
	}

	updateOptionalJwtDefaults(entries)

	cfg := entries[0].Settings["config"]
	require.Equal(t, []string{
		"-----BEGIN PUBLIC KEY-----\nabc\n-----END PUBLIC KEY-----",
		"-----BEGIN PUBLIC KEY-----\ndef\n-----END PUBLIC KEY-----",
	}, cfg["jwt_validation_pubkeys"])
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
