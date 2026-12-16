package audit

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/app-sre/vault-manager/pkg/vault"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestApplyAuditNamespaceHandling(t *testing.T) {
	var auditCalls int
	var enabledPath string

	masterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/secret/data/ent-admin":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"data": map[string]interface{}{
					"data": map[string]interface{}{
						"token": "ent-admin-token",
					},
				},
			})
		case r.URL.Path == "/v1/sys/audit" && r.Method == http.MethodGet:
			auditCalls++
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"data": map[string]interface{}{},
			})
		case r.URL.Path == "/v1/sys/audit/file" && r.Method == http.MethodPut:
			auditCalls++
			enabledPath = r.URL.Path
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer masterSrv.Close()

	var entAuditCalls int
	entSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/sys/auth":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"data": map[string]interface{}{},
			})
		case "/v1/sys/audit":
			entAuditCalls++
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"errors": []string{"cannot manage audit devices in a non-root namespace"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer entSrv.Close()

	t.Setenv("VAULT_ADDR", masterSrv.URL)
	t.Setenv("VAULT_NAMESPACE", "")
	t.Setenv("VAULT_AUTHTYPE", vault.TOKEN_AUTH)
	t.Setenv("VAULT_TOKEN", "master-root-token")

	instancesPayload, err := yaml.Marshal([]map[string]interface{}{
		{
			"address": masterSrv.URL,
			"auth": map[string]interface{}{
				"provider":     vault.TOKEN_AUTH,
				"secretEngine": vault.KV_V2,
				"token":        map[string]string{"path": "secret/master", "field": "token"},
			},
		},
		{
			"address":   entSrv.URL,
			"namespace": "admin",
			"auth": map[string]interface{}{
				"provider":     vault.TOKEN_AUTH,
				"secretEngine": vault.KV_V2,
				"token":        map[string]string{"path": "secret/ent-admin", "field": "token"},
			},
		},
	})
	require.NoError(t, err)

	keys := vault.GetInstances(instancesPayload, false, 2)
	entKey := vault.InstanceKey(entSrv.URL, "admin")
	require.ElementsMatch(t, []string{masterSrv.URL, entKey}, keys)

	cfg := config{}

	t.Run("skips namespaced instance when no audit devices are configured", func(t *testing.T) {
		entriesBytes, err := yaml.Marshal([]entry{})
		require.NoError(t, err)

		err = cfg.Apply(entKey, entriesBytes, false, 1)
		require.NoError(t, err)
		require.Equal(t, 0, entAuditCalls)
	})

	t.Run("returns error when audit devices are declared on a namespaced instance", func(t *testing.T) {
		entriesBytes, err := yaml.Marshal([]entry{
			{
				Path:        "file",
				Type:        "file",
				Description: "invalid namespaced audit device",
				Instance: vault.Instance{
					Address:   entSrv.URL,
					Namespace: "admin",
				},
				Options: map[string]string{"file_path": "/vault/audit/audit.log"},
			},
		})
		require.NoError(t, err)

		err = cfg.Apply(entKey, entriesBytes, false, 1)
		require.Error(t, err)
		require.Contains(t, err.Error(), "root-namespace only")
		require.Equal(t, 0, entAuditCalls)
	})

	t.Run("reconciles audit devices normally for root-namespace instance", func(t *testing.T) {
		entriesBytes, err := yaml.Marshal([]entry{
			{
				Path:        "file",
				Type:        "file",
				Description: "root file audit",
				Instance: vault.Instance{
					Address: masterSrv.URL,
				},
				Options: map[string]string{"file_path": "/vault/audit/audit.log"},
			},
		})
		require.NoError(t, err)

		err = cfg.Apply(masterSrv.URL, entriesBytes, false, 1)
		require.NoError(t, err)
		require.Equal(t, 2, auditCalls)
		require.Equal(t, "/v1/sys/audit/file", enabledPath)
	})
}
