package role

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// jwt roles are declared with the oidc options variant (the only variant whose
// role_type enum accepts "jwt") but with a top-level type matching the auth
// mount they live on ("jwt"), so the oidc-oriented normalization must also run
// for them: token_policies arrives as a list of policy objects that the Vault
// API expects as a list of policy names, and bound_claims/claim_mappings
// arrive as JSON strings that the Vault API expects as maps.

func TestFormatPolicyRefsJwt(t *testing.T) {
	roles := []entry{
		{
			Name: "jwt-role",
			Type: "jwt",
			Options: map[string]interface{}{
				"role_type": "jwt",
				"token_policies": []interface{}{
					map[interface{}]interface{}{"name": "app-interface-ci-policy"},
					map[interface{}]interface{}{"name": "other-policy"},
				},
			},
		},
	}

	err := formatPolicyRefs(roles)
	require.NoError(t, err)
	require.Equal(t, []string{"app-interface-ci-policy", "other-policy"},
		roles[0].Options["token_policies"])
}

func TestFormatPolicyRefsOidcUnchanged(t *testing.T) {
	roles := []entry{
		{
			Name: "oidc-role",
			Type: "oidc",
			Options: map[string]interface{}{
				"role_type": "oidc",
				"token_policies": []interface{}{
					map[interface{}]interface{}{"name": "some-policy"},
				},
			},
		},
	}

	err := formatPolicyRefs(roles)
	require.NoError(t, err)
	require.Equal(t, []string{"some-policy"}, roles[0].Options["token_policies"])
}

func TestUnmarshallOptionObjectsJwt(t *testing.T) {
	roles := []entry{
		{
			Name: "jwt-role",
			Type: "jwt",
			Options: map[string]interface{}{
				"role_type":      "jwt",
				"bound_claims":   `{"job_project_id":"13582","pipeline_source":"merge_request_event"}`,
				"claim_mappings": `{"groups":"groups"}`,
			},
		},
	}

	err := unmarshallOptionObjects(roles)
	require.NoError(t, err)
	require.Equal(t,
		map[string]interface{}{"job_project_id": "13582", "pipeline_source": "merge_request_event"},
		roles[0].Options["bound_claims"])
	require.Equal(t,
		map[string]interface{}{"groups": "groups"},
		roles[0].Options["claim_mappings"])
}

func TestUnmarshallOptionObjectsNilClaimsUnchanged(t *testing.T) {
	// graphql assigns nil to attributes not included in the definition; the
	// unmarshal helper must leave them nil so the deep-equal comparison
	// against an unset existing value still holds
	roles := []entry{
		{
			Name:    "jwt-role",
			Type:    "jwt",
			Options: map[string]interface{}{"bound_claims": nil},
		},
	}

	err := unmarshallOptionObjects(roles)
	require.NoError(t, err)
	require.Nil(t, roles[0].Options["bound_claims"])
}

func TestUnmarshallOptionObjectsNonJwtUntouched(t *testing.T) {
	boundClaims := `{"foo":"bar"}`
	roles := []entry{
		{
			Name:    "approle-role",
			Type:    "approle",
			Options: map[string]interface{}{"bound_claims": boundClaims},
		},
	}

	err := unmarshallOptionObjects(roles)
	require.NoError(t, err)
	require.Equal(t, boundClaims, roles[0].Options["bound_claims"])
}
