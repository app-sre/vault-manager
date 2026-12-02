package vault

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/hashicorp/vault/api"
	"github.com/stretchr/testify/require"
)

func TestNormalizeNamespace(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"", ""},
		{"   ", ""},
		{"/", ""},
		{"admin", "admin"},
		{"/admin/", "admin"},
		{" admin/team-a/ ", "admin/team-a"},
	}

	for _, tt := range tests {
		require.Equal(t, tt.expected, NormalizeNamespace(tt.input))
	}
}

func TestInstanceKey(t *testing.T) {
	tests := []struct {
		address   string
		namespace string
		expected  string
	}{
		{"https://vault.example.com", "", "https://vault.example.com"},
		{"https://vault.example.com/", "", "https://vault.example.com/"},
		{"https://vault.example.com", "/", "https://vault.example.com"},
		{"https://vault.example.com", "admin", "https://vault.example.com/admin"},
		{"https://vault.example.com/", "admin", "https://vault.example.com/admin"},
		{"https://vault.example.com", "/admin/team-a/", "https://vault.example.com/admin/team-a"},
	}

	for _, tt := range tests {
		inst := Instance{Address: tt.address, Namespace: tt.namespace}
		require.Equal(t, tt.expected, InstanceKey(tt.address, tt.namespace))
		require.Equal(t, tt.expected, inst.Key())
	}
}

func TestProcessInstances(t *testing.T) {
	t.Run("distinct namespaces on same endpoint produce separate keys", func(t *testing.T) {
		instances := []Instance{
			{
				Address:   "https://vault-ent.example.com",
				Namespace: "admin",
				Auth: auth{
					Provider:     TOKEN_AUTH,
					SecretEngine: KV_V2,
					Token:        secret{Path: "secret/admin", Field: "token"},
				},
			},
			{
				Address:   "https://vault-ent.example.com",
				Namespace: "admin/team-a",
				Auth: auth{
					Provider:     TOKEN_AUTH,
					SecretEngine: KV_V2,
					Token:        secret{Path: "secret/team-a", Field: "token"},
				},
			},
			{
				Address: "https://vault-root.example.com",
				Auth: auth{
					Provider:     TOKEN_AUTH,
					SecretEngine: KV_V2,
					Token:        secret{Path: "secret/root", Field: "token"},
				},
			},
		}

		creds, err := processInstances(instances, false)
		require.NoError(t, err)
		require.Len(t, creds, 3)

		adminBundle, ok := creds["https://vault-ent.example.com/admin"]
		require.True(t, ok)
		require.Equal(t, "https://vault-ent.example.com", adminBundle.Address)
		require.Equal(t, "admin", adminBundle.Namespace)

		teamBundle, ok := creds["https://vault-ent.example.com/admin/team-a"]
		require.True(t, ok)
		require.Equal(t, "https://vault-ent.example.com", teamBundle.Address)
		require.Equal(t, "admin/team-a", teamBundle.Namespace)

		rootBundle, ok := creds["https://vault-root.example.com"]
		require.True(t, ok)
		require.Equal(t, "https://vault-root.example.com", rootBundle.Address)
		require.Equal(t, "", rootBundle.Namespace)
	})

	t.Run("duplicate address and namespace returns error", func(t *testing.T) {
		instances := []Instance{
			{
				Address:   "https://vault-ent.example.com",
				Namespace: "admin",
				Auth: auth{
					Provider:     TOKEN_AUTH,
					SecretEngine: KV_V2,
					Token:        secret{Path: "secret/a", Field: "token"},
				},
			},
			{
				Address:   "https://vault-ent.example.com",
				Namespace: "/admin/",
				Auth: auth{
					Provider:     TOKEN_AUTH,
					SecretEngine: KV_V2,
					Token:        secret{Path: "secret/b", Field: "token"},
				},
			},
		}

		_, err := processInstances(instances, false)
		require.Error(t, err)
		require.Contains(t, err.Error(), "duplicate vault instance definition")
	})
}

func TestInitClientsAndNamespaceHeaders(t *testing.T) {
	// Master Vault server (root namespace) holding AppRole credentials for secondary namespaces.
	masterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/secret/data/ent-admin":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"data": map[string]interface{}{
					"data": map[string]interface{}{
						"role_id":   "admin-role-id",
						"secret_id": "admin-secret-id",
					},
				},
			})
		case "/v1/secret/data/ent-team-a":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"data": map[string]interface{}{
					"data": map[string]interface{}{
						"role_id":   "team-a-role-id",
						"secret_id": "team-a-secret-id",
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer masterSrv.Close()

	// Enterprise Vault server recording X-Vault-Namespace headers per request.
	var mu sync.Mutex
	loginNamespaces := map[string]string{}
	listAuthNamespaces := []string{}
	healthNamespaceHeader := "UNSET"

	entSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		ns := r.Header.Get("X-Vault-Namespace")

		switch r.URL.Path {
		case "/v1/auth/approle/login":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			loginNamespaces[body["role_id"]] = ns
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"auth": map[string]interface{}{
					"client_token": "tok-" + ns,
				},
			})
		case "/v1/sys/auth":
			mu.Lock()
			listAuthNamespaces = append(listAuthNamespaces, ns)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"data": map[string]interface{}{},
			})
		case "/v1/sys/health":
			mu.Lock()
			healthNamespaceHeader = ns
			mu.Unlock()
			// Mirror real Vault Enterprise behavior: sys/health rejects X-Vault-Namespace with 403.
			if ns != "" {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"errors": []string{"permission denied"},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"initialized": true,
				"sealed":      false,
				"version":     "2.2.2+ent.hsm.fips1403",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer entSrv.Close()

	t.Setenv("VAULT_ADDR", masterSrv.URL)
	t.Setenv("VAULT_NAMESPACE", "")
	t.Setenv("VAULT_AUTHTYPE", TOKEN_AUTH)
	t.Setenv("VAULT_TOKEN", "master-root-token")

	instances := []Instance{
		{
			Address: masterSrv.URL,
			Auth: auth{
				Provider:     TOKEN_AUTH,
				SecretEngine: KV_V2,
				Token:        secret{Path: "secret/master", Field: "token"},
			},
		},
		{
			Address:   entSrv.URL,
			Namespace: "admin",
			Auth: auth{
				Provider:     APPROLE_AUTH,
				SecretEngine: KV_V2,
				RoleID:       secret{Path: "secret/ent-admin", Field: "role_id"},
				SecretID:     secret{Path: "secret/ent-admin", Field: "secret_id"},
			},
		},
		{
			Address:   entSrv.URL,
			Namespace: "admin/team-a",
			Auth: auth{
				Provider:     APPROLE_AUTH,
				SecretEngine: KV_V2,
				RoleID:       secret{Path: "secret/ent-team-a", Field: "role_id"},
				SecretID:     secret{Path: "secret/ent-team-a", Field: "secret_id"},
			},
		},
	}

	creds, err := processInstances(instances, false)
	require.NoError(t, err)
	initClients(creds, 4)

	adminKey := InstanceKey(entSrv.URL, "admin")
	teamKey := InstanceKey(entSrv.URL, "admin/team-a")

	require.Equal(t, "", GetNamespace(masterSrv.URL))
	require.Equal(t, "admin", GetNamespace(adminKey))
	require.Equal(t, "admin/team-a", GetNamespace(teamKey))

	adminInst := GetInstance(adminKey)
	require.Equal(t, entSrv.URL, adminInst.Address)
	require.Equal(t, "admin", adminInst.Namespace)
	require.Equal(t, adminKey, adminInst.Key())

	require.Equal(t, "admin", loginNamespaces["admin-role-id"])
	require.Equal(t, "admin/team-a", loginNamespaces["team-a-role-id"])
	require.ElementsMatch(t, []string{"admin", "admin/team-a"}, listAuthNamespaces)

	// GetVaultVersion must strip X-Vault-Namespace for sys/health without mutating the client.
	ver, err := GetVaultVersion(adminKey)
	require.NoError(t, err)
	require.Equal(t, "2.2.2+ent.hsm.fips1403", ver)
	require.Equal(t, "", healthNamespaceHeader)
	require.Equal(t, "admin", GetNamespace(adminKey))
}

func TestConfigureMasterNamespaceIsolation(t *testing.T) {
	// Master Vault runs in namespace "admin" via VAULT_NAMESPACE env var.
	var masterSecretNS string
	masterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/secret/data/secondary" {
			masterSecretNS = r.Header.Get("X-Vault-Namespace")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"data": map[string]interface{}{
					"data": map[string]interface{}{
						"token": "secondary-root-token",
					},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer masterSrv.Close()

	// Secondary Vault is a root-namespace cluster (namespace omitted).
	// It must NOT inherit VAULT_NAMESPACE=admin from the process environment.
	var secondaryListAuthNS string
	secondarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/sys/auth" {
			secondaryListAuthNS = r.Header.Get("X-Vault-Namespace")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"data": map[string]interface{}{},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer secondarySrv.Close()

	t.Setenv("VAULT_ADDR", masterSrv.URL)
	t.Setenv("VAULT_NAMESPACE", "admin")
	t.Setenv("VAULT_AUTHTYPE", TOKEN_AUTH)
	t.Setenv("VAULT_TOKEN", "master-admin-token")

	instances := []Instance{
		{
			Address:   masterSrv.URL,
			Namespace: "admin",
			Auth: auth{
				Provider:     TOKEN_AUTH,
				SecretEngine: KV_V2,
				Token:        secret{Path: "secret/master", Field: "token"},
			},
		},
		{
			Address: secondarySrv.URL,
			Auth: auth{
				Provider:     TOKEN_AUTH,
				SecretEngine: KV_V2,
				Token:        secret{Path: "secret/secondary", Field: "token"},
			},
		},
	}

	creds, err := processInstances(instances, false)
	require.NoError(t, err)
	initClients(creds, 2)

	masterKey := InstanceKey(masterSrv.URL, "admin")
	require.Equal(t, "admin", GetNamespace(masterKey))
	require.Equal(t, "", GetNamespace(secondarySrv.URL))
	require.Equal(t, "admin", masterSecretNS)
	require.Equal(t, "", secondaryListAuthNS)
}

func TestConfigureMasterAutoDetectsSingleNamespacedInstance(t *testing.T) {
	var loginNS string
	masterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/auth/approle/login" {
			loginNS = r.Header.Get("X-Vault-Namespace")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"auth": map[string]interface{}{
					"client_token": "tok-admin",
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer masterSrv.Close()

	t.Setenv("VAULT_ADDR", masterSrv.URL)
	t.Setenv("VAULT_NAMESPACE", "")
	t.Setenv("VAULT_AUTHTYPE", APPROLE_AUTH)
	t.Setenv("VAULT_ROLE_ID", "role-1")
	t.Setenv("VAULT_SECRET_ID", "secret-1")

	instances := []Instance{
		{
			Address:   masterSrv.URL,
			Namespace: "admin",
			Auth: auth{
				Provider:     APPROLE_AUTH,
				SecretEngine: KV_V2,
				RoleID:       secret{Path: "secret/master", Field: "role_id"},
				SecretID:     secret{Path: "secret/master", Field: "secret_id"},
			},
		},
	}

	creds, err := processInstances(instances, false)
	require.NoError(t, err)
	initClients(creds, 1)

	masterKey := InstanceKey(masterSrv.URL, "admin")
	require.Equal(t, "admin", GetNamespace(masterKey))
	require.Equal(t, "admin", loginNS)
}

func TestResolveMasterInstance(t *testing.T) {
	const vaultAddr = "https://vault.example.com"

	t.Run("exact root namespace match", func(t *testing.T) {
		creds := map[string]AuthBundle{
			vaultAddr: {
				Address:      vaultAddr,
				Namespace:    "",
				KubeRoleName: "root-role",
			},
			vaultAddr + "/admin": {
				Address:      vaultAddr,
				Namespace:    "admin",
				KubeRoleName: "admin-role",
			},
		}

		key, ns, bundle, err := resolveMasterInstance(vaultAddr, "", creds)
		require.NoError(t, err)
		require.Equal(t, vaultAddr, key)
		require.Equal(t, "", ns)
		require.Equal(t, "root-role", bundle.KubeRoleName)
	})

	t.Run("exact explicit VAULT_NAMESPACE match across multiple namespaces", func(t *testing.T) {
		creds := map[string]AuthBundle{
			vaultAddr + "/admin": {
				Address:      vaultAddr,
				Namespace:    "admin",
				KubeRoleName: "admin-role",
			},
			vaultAddr + "/admin/team-a": {
				Address:      vaultAddr,
				Namespace:    "admin/team-a",
				KubeRoleName: "team-a-role",
			},
		}

		key, ns, bundle, err := resolveMasterInstance(vaultAddr, "/admin/team-a/", creds)
		require.NoError(t, err)
		require.Equal(t, vaultAddr+"/admin/team-a", key)
		require.Equal(t, "admin/team-a", ns)
		require.Equal(t, "team-a-role", bundle.KubeRoleName)
	})

	t.Run("auto-detects single namespaced instance when VAULT_NAMESPACE is unset", func(t *testing.T) {
		creds := map[string]AuthBundle{
			vaultAddr + "/admin": {
				Address:      vaultAddr,
				Namespace:    "admin",
				KubeRoleName: "admin-role",
			},
			"https://other.example.com": {
				Address:      "https://other.example.com",
				Namespace:    "",
				KubeRoleName: "other-role",
			},
		}

		key, ns, bundle, err := resolveMasterInstance(vaultAddr, "", creds)
		require.NoError(t, err)
		require.Equal(t, vaultAddr+"/admin", key)
		require.Equal(t, "admin", ns)
		require.Equal(t, "admin-role", bundle.KubeRoleName)
	})

	t.Run("fails when VAULT_NAMESPACE is unset and multiple namespaced instances share VAULT_ADDR", func(t *testing.T) {
		creds := map[string]AuthBundle{
			vaultAddr + "/admin": {
				Address:      vaultAddr,
				Namespace:    "admin",
				KubeRoleName: "admin-role",
			},
			vaultAddr + "/team-a": {
				Address:      vaultAddr,
				Namespace:    "team-a",
				KubeRoleName: "team-a-role",
			},
		}

		key, ns, bundle, err := resolveMasterInstance(vaultAddr, "", creds)
		require.Error(t, err)
		require.Contains(t, err.Error(), "ambiguous master instance; set VAULT_NAMESPACE explicitly")
		require.Empty(t, key)
		require.Empty(t, ns)
		require.Equal(t, AuthBundle{}, bundle)
	})

	t.Run("fails when VAULT_ADDR is not declared in vault_instances", func(t *testing.T) {
		creds := map[string]AuthBundle{
			"https://other.example.com": {
				Address: "https://other.example.com",
			},
		}

		key, ns, bundle, err := resolveMasterInstance(vaultAddr, "", creds)
		require.Error(t, err)
		require.Contains(t, err.Error(), "not declared in vault_instances")
		require.Empty(t, key)
		require.Empty(t, ns)
		require.Equal(t, AuthBundle{}, bundle)
	})

	t.Run("fails when explicit VAULT_NAMESPACE is not declared in vault_instances", func(t *testing.T) {
		creds := map[string]AuthBundle{
			vaultAddr + "/admin": {
				Address:   vaultAddr,
				Namespace: "admin",
			},
		}

		key, ns, bundle, err := resolveMasterInstance(vaultAddr, "nonexistent", creds)
		require.Error(t, err)
		require.Contains(t, err.Error(), "not declared in vault_instances")
		require.Empty(t, key)
		require.Empty(t, ns)
		require.Equal(t, AuthBundle{}, bundle)
	})
}

func TestDeclaredInstanceKeysFiltersUndeclaredClients(t *testing.T) {
	vaultClientsMu.Lock()
	prevClients := vaultClients
	vaultClients = map[string]*api.Client{
		"https://vault.example.com/admin":  {},
		"https://vault.example.com/team-a": {},
		"https://vault.example.com":        {}, // undeclared bare-address client
	}
	vaultClientsMu.Unlock()
	t.Cleanup(func() {
		vaultClientsMu.Lock()
		vaultClients = prevClients
		vaultClientsMu.Unlock()
	})

	declared := map[string]AuthBundle{
		"https://vault.example.com/admin":  {Address: "https://vault.example.com", Namespace: "admin"},
		"https://vault.example.com/team-a": {Address: "https://vault.example.com", Namespace: "team-a"},
	}

	keys := declaredInstanceKeys(declared)
	require.ElementsMatch(t, []string{
		"https://vault.example.com/admin",
		"https://vault.example.com/team-a",
	}, keys)
}
