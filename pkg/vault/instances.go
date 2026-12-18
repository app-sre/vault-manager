package vault

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/app-sre/vault-manager/pkg/utils"
	"github.com/hashicorp/vault/api"
	"github.com/hashicorp/vault/api/auth/approle"
	"github.com/hashicorp/vault/api/auth/kubernetes"
	log "github.com/sirupsen/logrus"
)

type Instance struct {
	Address   string `yaml:"address"`
	Namespace string `yaml:"namespace"`
	Auth      auth   `yaml:"auth"`
}

// NormalizeNamespace trims whitespace and leading/trailing slashes from a
// Vault Enterprise namespace path.
func NormalizeNamespace(namespace string) string {
	return strings.Trim(strings.TrimSpace(namespace), "/")
}

// InstanceKey returns the unique client/reconciliation key for a Vault
// instance. When namespace is empty, it returns address unchanged to preserve
// backward compatibility with existing logs, metrics, and configurations. When
// namespace is set, it appends the normalized namespace so multiple namespaces
// on the same Vault endpoint can be managed independently.
func InstanceKey(address, namespace string) string {
	ns := NormalizeNamespace(namespace)
	if ns == "" {
		return address
	}
	return fmt.Sprintf("%s/%s", strings.TrimRight(address, "/"), ns)
}

// Key returns the unique reconciliation key for this Vault instance.
func (i Instance) Key() string {
	return InstanceKey(i.Address, i.Namespace)
}

type auth struct {
	Provider     string `yaml:"provider"`
	KubeRoleName string `yaml:"kubeRoleName"`
	SecretEngine string `yaml:"secretEngine"`
	RoleID       secret `yaml:"roleID"`
	SecretID     secret `yaml:"secretID"`
	Token        secret `yaml:"token"`
}

type secret struct {
	Path    string `yaml:"path"`
	Field   string `yaml:"field"`
	Version string `yaml:"version"`
}

type VaultSecret struct {
	Name    string
	Type    string
	Path    string
	Field   string
	Version string
}

type AuthBundle struct {
	Address      string
	Namespace    string
	KubeRoleName string
	SecretEngine string
	VaultSecrets []*VaultSecret
}

// names to assign to access attributes
const (
	ROLE_ID      = "roleID"
	SECRET_ID    = "secretID"
	TOKEN        = "token"
	APPROLE_AUTH = "approle"
	TOKEN_AUTH   = "token"
	KV_V1        = "kv_v1"
	KV_V2        = "kv_v2"
)

const (
	// How long before a client login attempt to Vault is timed out.
	defaultClientLoginTimeout = 60 * time.Second

	// How many times attempt to retry when failing
	// to retrieve a valid client token.
	defaultTokenRetryAttempts = 10

	// How long to sleep in between each retry attempt.
	defaultTokenRetrySleep = 250 * time.Millisecond
)

// global that maps instance addresses to configured vault clients
// initialization process is triggered by call to GetInstances()
// GetInstances() is called a single time within main
var (
	vaultClients   map[string]*api.Client
	vaultClientsMu sync.RWMutex
)

// Utilized to initialize vault instance clients for use by other toplevel integrations
// returns list of instance addresses being included in reconcile
func GetInstances(entriesBytes []byte, kubeAuth bool, threadPoolSize int) []string {
	var instances []Instance
	if err := yaml.Unmarshal(entriesBytes, &instances); err != nil {
		log.WithError(err).Fatal("[Vault Instance] failed to decode instance configuration")
	}

	instanceCreds, err := processInstances(instances, kubeAuth)
	if err != nil {
		log.WithError(err).Fatal("[Vault Instance] failed to retrieve access credentials")
	}
	initClients(instanceCreds, threadPoolSize)

	// return list of declared instance keys that clients were initialized for
	return declaredInstanceKeys(instanceCreds)
}

// declaredInstanceKeys returns the initialized client keys that are declared
// in instanceCreds so undeclared instances can never reach reconciliation.
func declaredInstanceKeys(instanceCreds map[string]AuthBundle) []string {
	vaultClientsMu.RLock()
	defer vaultClientsMu.RUnlock()

	addresses := make([]string, 0, len(instanceCreds))
	for address := range vaultClients {
		if _, declared := instanceCreds[address]; declared {
			addresses = append(addresses, address)
		}
	}
	return addresses
}

// generates map of instance keys to access credentials stored in master vault
func processInstances(instances []Instance, kubeAuth bool) (map[string]AuthBundle, error) {
	instanceCreds := make(map[string]AuthBundle)
	for _, i := range instances {
		key := i.Key()
		if _, exists := instanceCreds[key]; exists {
			return nil, fmt.Errorf("duplicate vault instance definition for `%s`", key)
		}
		bundle := AuthBundle{
			Address:   i.Address,
			Namespace: NormalizeNamespace(i.Namespace),
		}
		// conditions should only be met within cluster deployments
		if kubeAuth && len(i.Auth.KubeRoleName) > 0 {
			bundle.KubeRoleName = i.Auth.KubeRoleName
		} else {
			bundle.SecretEngine = i.Auth.SecretEngine
			switch strings.ToLower(i.Auth.Provider) {
			case APPROLE_AUTH:
				// ensure required values exist
				if i.Auth.RoleID.Field == "" || i.Auth.RoleID.Path == "" || i.Auth.SecretID.Field == "" || i.Auth.SecretID.Path == "" {
					return nil, errors.New("required AppRole authentication attribute is missing")
				}
				bundle.VaultSecrets = []*VaultSecret{
					{
						Name:    ROLE_ID,
						Type:    APPROLE_AUTH,
						Path:    i.Auth.RoleID.Path,
						Field:   i.Auth.RoleID.Field,
						Version: i.Auth.RoleID.Version,
					},
					{
						Name:    SECRET_ID,
						Type:    APPROLE_AUTH,
						Path:    i.Auth.SecretID.Path,
						Field:   i.Auth.SecretID.Field,
						Version: i.Auth.SecretID.Version,
					},
				}
			case TOKEN_AUTH:
				if i.Auth.Token.Field == "" || i.Auth.Token.Path == "" {
					return nil, errors.New("required Token authentication attribute is missing")
				}
				bundle.VaultSecrets = []*VaultSecret{
					{
						Name:    TOKEN,
						Type:    TOKEN_AUTH,
						Path:    i.Auth.Token.Path,
						Field:   i.Auth.Token.Field,
						Version: i.Auth.Token.Version,
					},
				}
			default:
				return nil, fmt.Errorf("unable to process `auth` attribute of instance definition with address `%s`", i.Address)
			}
		}
		instanceCreds[key] = bundle
	}
	return instanceCreds, nil
}

// Creates global map of all vault clients defined in a-i
// This allows reconciliation of multiple vault instances
func initClients(instanceCreds map[string]AuthBundle, threadPoolSize int) {
	vaultClientsMu.Lock()
	vaultClients = make(map[string]*api.Client) // THIS IS THE GLOBAL
	vaultClientsMu.Unlock()
	masterKey := configureMaster(instanceCreds)
	bwg := utils.NewBoundedWaitGroup(threadPoolSize)
	// read access credentials for other vault instances and configure clients
	for key, bundle := range instanceCreds {
		// client already configured separately for master
		if key != masterKey {
			bwg.Add(1)
			go createClient(key, masterKey, bundle, &bwg)
		}
	}
	bwg.Wait()
}

// resolveMasterInstance resolves the master Vault instance key, namespace, and
// auth bundle from VAULT_ADDR, optional VAULT_NAMESPACE, and the declared
// vault_instances map. It fails fast if VAULT_NAMESPACE is unset and multiple
// namespaced instances share VAULT_ADDR, or if the resolved master instance is
// not declared in instanceCreds.
func resolveMasterInstance(address, rawNamespace string, instanceCreds map[string]AuthBundle) (string, string, AuthBundle, error) {
	masterNamespace := NormalizeNamespace(rawNamespace)
	masterKey := InstanceKey(address, masterNamespace)
	if bundle, exists := instanceCreds[masterKey]; exists {
		return masterKey, masterNamespace, bundle, nil
	}

	if masterNamespace == "" {
		// If VAULT_NAMESPACE is not set in the environment, match a single
		// namespaced instance configured for VAULT_ADDR (e.g. HCP Vault or
		// self-managed Vault Enterprise using a single admin namespace).
		var matchedKey string
		var matchedBundle AuthBundle
		matchCount := 0
		for key, bundle := range instanceCreds {
			if bundle.Address == address {
				matchedKey = key
				matchedBundle = bundle
				matchCount++
			}
		}
		if matchCount == 1 {
			return matchedKey, matchedBundle.Namespace, matchedBundle, nil
		}
		if matchCount > 1 {
			return "", "", AuthBundle{}, fmt.Errorf(
				"ambiguous master instance; set VAULT_NAMESPACE explicitly (address=%q, matches=%d)",
				address, matchCount,
			)
		}
	}

	return "", "", AuthBundle{}, fmt.Errorf(
		"master instance %q is not declared in vault_instances (check VAULT_ADDR/VAULT_NAMESPACE for typos, trailing slash mismatches, or a missing vault_instances entry)",
		masterKey,
	)
}

// configureMaster initializes vault client for the master instance
// This is the only client that can be configured using environment variables
// env vars: VAULT_ADDR, VAULT_NAMESPACE, VAULT_AUTHTYPE, VAULT_ROLE_ID, VAULT_SECRET_ID, VAULT_TOKEN
func configureMaster(instanceCreds map[string]AuthBundle) string {
	masterVaultCFG := api.DefaultConfig()
	masterVaultCFG.Address = mustGetenv("VAULT_ADDR")
	masterVaultCFG.MaxRetries = 10
	masterVaultCFG.MinRetryWait = 1 * time.Second
	masterVaultCFG.MaxRetryWait = 30 * time.Second

	client, err := api.NewClient(masterVaultCFG)
	if err != nil {
		log.WithError(err).Fatal("[Vault Client] failed to initialize master Vault client")
	}

	masterKey, masterNamespace, masterAuthBundle, err := resolveMasterInstance(
		masterVaultCFG.Address,
		defaultGetenv("VAULT_NAMESPACE", ""),
		instanceCreds,
	)
	if err != nil {
		log.WithError(err).Fatal("[Vault Client] failed to resolve master Vault instance")
	}

	applyNamespace(client, masterNamespace)

	ctxTimeout, cancel := context.WithTimeout(context.Background(), defaultClientLoginTimeout)
	defer cancel()

	// indicates kube auth should be utilized
	if len(masterAuthBundle.KubeRoleName) > 0 {
		err := configureKubeAuthClient(ctxTimeout, client, masterAuthBundle)
		if err != nil {
			log.WithError(err).Fatal("[Vault Client] failed to configure master client using Kubernetes authentication")
		}
	} else {
		authType := defaultGetenv("VAULT_AUTHTYPE", "approle")
		switch strings.ToLower(authType) {
		case APPROLE_AUTH:
			roleID := mustGetenv("VAULT_ROLE_ID")
			secretID := mustGetenv("VAULT_SECRET_ID")

			err := configureAppRoleAuthClient(ctxTimeout, client, roleID, secretID)
			if err != nil {
				log.WithError(err).Fatal("[Vault Client] failed to login to master Vault with AppRole")
			}
		case TOKEN_AUTH:
			client.SetToken(mustGetenv("VAULT_TOKEN"))
		default:
			log.WithField("authType", authType).Fatal("[Vault Client] unsupported authentication type")
		}
	}

	vaultClientsMu.Lock()
	vaultClients[masterKey] = client
	vaultClientsMu.Unlock()
	return masterKey
}

func configureKubeAuthClient(ctx context.Context, client *api.Client, bundle AuthBundle) error {
	mount := mustGetenv("KUBE_AUTH_MOUNT")
	kubeSATokenPath := mustGetenv("KUBE_SA_TOKEN_PATH")

	auth, err := kubernetes.NewKubernetesAuth(
		bundle.KubeRoleName,
		kubernetes.WithServiceAccountTokenPath(kubeSATokenPath),
		kubernetes.WithMountPath(mount),
	)
	if err != nil {
		return err
	}

	return login(ctx, client, auth)
}

func configureAppRoleAuthClient(ctx context.Context, client *api.Client, roleID, secretID string) error {
	auth, err := approle.NewAppRoleAuth(
		roleID,
		&approle.SecretID{FromString: secretID},
	)
	if err != nil {
		return err
	}

	return login(ctx, client, auth)
}

func login(ctx context.Context, client *api.Client, auth api.AuthMethod) error {
	err := utils.Retry(defaultTokenRetryAttempts, defaultTokenRetrySleep, func() error {
		_, err := client.Auth().Login(ctx, auth)
		if err != nil {
			const clientTokenError = `client token not set`
			// The high-level client API also issues a write to the AppRole
			// mount endpoint to "login" to obtain a new token. The request
			// might return an empty response without necessarily failing.
			// As such, the high-level API checks for the presence of the
			// client token and returns an error if there is none. We then
			// attempt to retry the login attempt.
			if strings.Contains(err.Error(), clientTokenError) {
				log.Warn("[Vault Client] received empty authentication information. Retrying...")
				return err
			}
			return utils.RetryStop(err)
		}
		return nil
	})
	if err != nil {
		return err
	}

	return nil
}

// applyNamespace explicitly sets or clears the client namespace header so
// secondary clients never accidentally inherit VAULT_NAMESPACE from the environment.
func applyNamespace(client *api.Client, namespace string) {
	ns := NormalizeNamespace(namespace)
	if ns != "" {
		client.SetNamespace(ns)
	} else {
		client.ClearNamespace()
	}
}

// goroutine support function for initClients()
// initializes one vault client
func createClient(instanceKey string, masterKey string, bundle AuthBundle, bwg *utils.BoundedWaitGroup) {
	defer bwg.Done()

	config := api.DefaultConfig()
	config.Address = bundle.Address
	config.MaxRetries = 10
	config.MinRetryWait = 1 * time.Second
	config.MaxRetryWait = 30 * time.Second
	client, err := api.NewClient(config)
	if err != nil {
		log.WithError(err).Errorf("[Vault Client] failed to initialize Vault client for `%s`", instanceKey)
		log.Warnf("SKIPPING ALL RECONCILIATION FOR: %s", instanceKey)
		return // Skip entire reconciliation for this instance.
	}

	// Set or clear namespace before authenticating so login and subsequent
	// requests target the instance's configured namespace.
	applyNamespace(client, bundle.Namespace)

	ctxTimeout, cancel := context.WithTimeout(context.Background(), defaultClientLoginTimeout)
	defer cancel()

	// indicates kube auth should be utilized
	if len(bundle.KubeRoleName) > 0 {
		err := configureKubeAuthClient(ctxTimeout, client, bundle)
		if err != nil {
			log.WithError(err).Errorf("[Vault Client] failed to login to `%s` with Kubernetes credentials", instanceKey)
			log.Warnf("SKIPPING ALL RECONCILIATION FOR: %s", instanceKey)
			return // Skip entire reconciliation for this instance.
		}
	} else {
		accessCreds := make(map[string]string)
		for _, cred := range bundle.VaultSecrets {
			// masterKey hard-coded because all "child" vault access credentials must be pulled from master
			processedCred, err := GetVaultSecretField(masterKey, cred.Path, cred.Field, bundle.SecretEngine)
			if err != nil {
				log.WithError(err).Fatal("[Vault Client] unable to retrieve credentials from master Vault")
			}
			accessCreds[cred.Name] = processedCred
		}

		// at minimum, one element will exist in secrets regardless of type
		// type is same across all VaultSecrets associated with a particular instance
		switch bundle.VaultSecrets[0].Type {
		case APPROLE_AUTH:
			err := configureAppRoleAuthClient(ctxTimeout, client, accessCreds[ROLE_ID], accessCreds[SECRET_ID])
			if err != nil {
				log.WithError(err).Errorf("[Vault Client] failed to login to `%s` with AppRole credentials", instanceKey)
				log.Warnf("SKIPPING ALL RECONCILIATION FOR: %s", instanceKey)
				return // Skip entire reconciliation for this instance.
			}
		case TOKEN_AUTH:
			client.SetToken(accessCreds[TOKEN])
		}
	}

	// test client
	_, err = client.Sys().ListAuth()
	if err != nil {
		log.WithError(err).Errorf("[Vault Client] failed to login to `%s`", instanceKey)
		log.Warnf("SKIPPING ALL RECONCILIATION FOR: %s", instanceKey)
		return
	}

	// add new instanceKey/client pair to global
	vaultClientsMu.Lock()
	defer vaultClientsMu.Unlock()
	vaultClients[instanceKey] = client
}

// GetNamespace returns the Vault Enterprise namespace configured for the given
// instance key, or an empty string for root-namespace instances.
func GetNamespace(instanceKey string) string {
	return getClient(instanceKey).Namespace()
}

// GetInstance returns an Instance populated with the address and namespace of
// the configured client for the given instance key.
func GetInstance(instanceKey string) Instance {
	client := getClient(instanceKey)
	return Instance{
		Address:   client.Address(),
		Namespace: client.Namespace(),
	}
}

// returns the vault client associated with instance key
func getClient(instanceAddr string) *api.Client {
	vaultClientsMu.RLock()
	client := vaultClients[instanceAddr]
	vaultClientsMu.RUnlock()
	if client == nil {
		log.Fatalf("[Vault Client] client does not exist for address: %s", instanceAddr)
	}
	return client
}
