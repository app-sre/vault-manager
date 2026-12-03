// Package auth implements the application of a declarative configuration
// for Vault authentication backends.
package auth

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/app-sre/vault-manager/pkg/utils"
	"github.com/app-sre/vault-manager/pkg/vault"
	"github.com/app-sre/vault-manager/toplevel"
	"github.com/hashicorp/vault/api"
	log "github.com/sirupsen/logrus"
	"gopkg.in/yaml.v2"
)

type entry struct {
	Path           string                            `yaml:"_path"`
	Type           string                            `yaml:"type"`
	Description    string                            `yaml:"description"`
	Instance       vault.Instance                    `yaml:"instance"`
	Settings       map[string]map[string]interface{} `yaml:"settings"`
	PolicyMappings []policyMapping                   `yaml:"policy_mappings"`
}

type policyMapping struct {
	Policies    []map[string]interface{} `yaml:"policies"`
	Type        string                   `yaml:"type"`
	Description string                   `yaml:"description"`
}

const toplevelName = "vault_auth_backends"

var _ vault.Item = entry{}

var _ vault.Item = policyMapping{}

func (e entry) Key() string {
	return e.Path
}

func (e entry) KeyForType() string {
	return e.Type
}

func (e entry) KeyForDescription() string {
	return e.Description
}

func (e entry) Equals(i interface{}) bool {
	entry, ok := i.(entry)
	if !ok {
		return false
	}

	return vault.EqualPathNames(e.Path, entry.Path) &&
		e.Type == entry.Type
}

func (p policyMapping) KeyForType() string {
	return p.Type
}

func (p policyMapping) Key() string {
	// Implement a unique key for policyMapping, e.g., based on its type and description
	return fmt.Sprintf("%s:%s", p.Type, p.Description)
}

func (p policyMapping) KeyForDescription() string {
	return p.Description
}

func (p policyMapping) Equals(i interface{}) bool {
	policyMapping, ok := i.(policyMapping)
	if !ok {
		return false
	}
	return comparePolicies(p.Policies, policyMapping.Policies)
}

func comparePolicies(xpolicies, ypolicies []map[string]interface{}) bool {
	if len(xpolicies) != len(ypolicies) {
		return false
	}

	for i, xp := range xpolicies {
		if xp["name"].(string) != ypolicies[i]["name"].(string) {
			return false
		}
	}
	return true
}

type config struct{}

var _ toplevel.Configuration = config{}

func init() {
	toplevel.RegisterConfiguration(toplevelName, config{})
}

// Apply ensures that an instance of Vault's authentication backends are
// configured exactly as provided.
func (c config) Apply(address string, entriesBytes []byte, dryRun bool, threadPoolSize int) error {
	// Unmarshal the list of configured auth backends.
	var entries []entry
	if err := yaml.Unmarshal(entriesBytes, &entries); err != nil {
		log.WithError(err).Fatal("[Vault Auth] failed to decode auth backend configuration")
	}

	// Organize by instance
	instancesToDesired := make(map[string][]entry)
	for _, e := range entries {
		instancesToDesired[e.Instance.Address] = append(instancesToDesired[e.Instance.Address], e)
	}
	updateOptionalKubeDefaults(instancesToDesired[address])
	updateOptionalJwtDefaults(instancesToDesired[address])

	if unique := utils.ValidKeys(instancesToDesired[address],
		func(e entry) string {
			return e.Key()
		}); !unique {
		return fmt.Errorf("Duplicate key value detected within %s", toplevelName)
	}

	// Get the existing auth backends
	existingAuthMounts, err := vault.ListAuthBackends(address)
	if err != nil {
		return err
	}

	// Build an array of all the existing entries.
	existingBackends := make([]entry, 0)
	if existingAuthMounts != nil {
		for path, backend := range existingAuthMounts {
			existingBackends = append(existingBackends, entry{
				Path:        path,
				Type:        backend.Type,
				Description: backend.Description,
				Instance:    vault.Instance{Address: address},
			})
		}
	}

	// Perform auth reconcile
	toBeWritten, toBeDeleted, _ :=
		vault.DiffItems(asItems(instancesToDesired[address]), asItems(existingBackends))
	err = enableAuth(address, toBeWritten, dryRun)
	if err != nil {
		return err
	}
	err = configureAuthMounts(address, instancesToDesired[address], dryRun)
	if err != nil {
		return err
	}
	err = disableAuth(address, toBeDeleted, dryRun)
	if err != nil {
		return err
	}

	return nil
}

// updateOptionalKubeDefaults maps omitted optional attributes from desired to default values in existing
// this circumvents defining every attribute within kube auth mount definitions
func updateOptionalKubeDefaults(desired []entry) {
	defaults := map[string]interface{}{
		"disable_local_ca_jwt": false,
		"kubernetes_ca_cert":   "",
	}
	for _, auth := range desired {
		if strings.ToLower(auth.Type) == "kubernetes" {
			for _, cfg := range auth.Settings {
				for k, v := range defaults {
					// denotes that attr was not included in definition and graphql assigned nil
					// proceed with assigning default value that api would assign if attribute was omitted
					if cfg[k] == nil {
						cfg[k] = v
					}
				}
			}
		}
	}
}

// jwtAuthConfigAliases maps the graphql field aliases used in query.graphql
// for jwt auth settings back to the Vault API field names. default_role and
// oidc_discovery_url overlap with the oidc variant's same-named fields, which
// are non-nullable there and nullable here; GraphQL requires identical types
// for same-named fields selected in parallel fragments of one selection set,
// so the jwt fragment selects them under aliases.
var jwtAuthConfigAliases = map[string]string{
	"jwt_default_role":       "default_role",
	"jwt_oidc_discovery_url": "oidc_discovery_url",
}

// updateOptionalJwtDefaults maps the aliased graphql field names of desired
// jwt auth mount configs back to the Vault API field names, and maps omitted
// optional attributes to the values the Vault API reports for them when
// unset. Reading auth/<mount>/config returns an empty string for every unset
// string attribute and an empty list for every unset list attribute (the
// plugin always includes them in the response), so a nil value assigned by
// graphql for an attribute not included in the definition would otherwise
// never compare equal and the config would be rewritten on every reconcile.
func updateOptionalJwtDefaults(desired []entry) {
	defaults := map[string]interface{}{
		"default_role":           "",
		"oidc_discovery_url":     "",
		"oidc_discovery_ca_pem":  "",
		"jwks_url":               "",
		"bound_issuer":           "",
		"jwt_validation_pubkeys": []string{},
	}
	for _, auth := range desired {
		if strings.ToLower(auth.Type) == "jwt" {
			for _, cfg := range auth.Settings {
				// an empty config map means the graphql query did not select
				// the jwt fields at all (no matching fragment) - there is
				// nothing declared to manage, so neither alias mapping nor
				// defaults apply. Filling the defaults here would fabricate a
				// keyless config that Vault rejects ("exactly one of
				// jwt_validation_pubkeys, jwks_url or oidc_discovery_url must
				// be set").
				if len(cfg) == 0 {
					continue
				}
				for alias, name := range jwtAuthConfigAliases {
					if v, ok := cfg[alias]; ok {
						delete(cfg, alias)
						cfg[name] = v
					}
				}
				// Vault's API treats jwt_validation_pubkeys as a
				// comma-separated string slice and trims whitespace around
				// every element on write, so a PEM declared in a YAML block
				// scalar (trailing newline) is stored trimmed - comparing the
				// untrimmed desired value would rewrite the config on every
				// reconcile
				if pubkeys, ok := cfg["jwt_validation_pubkeys"].([]interface{}); ok {
					trimmed := make([]string, 0, len(pubkeys))
					for _, pk := range pubkeys {
						if s, ok := pk.(string); ok {
							trimmed = append(trimmed, strings.TrimSpace(s))
						}
					}
					cfg["jwt_validation_pubkeys"] = trimmed
				}
				for k, v := range defaults {
					// denotes that attr was not included in definition and graphql assigned nil
					// proceed with assigning default value that api would assign if attribute was omitted
					if cfg[k] == nil {
						cfg[k] = v
					}
				}
			}
		}
	}
}

func enableAuth(instanceAddr string, toBeWritten []vault.Item, dryRun bool) error {
	// TODO(riuvshin): implement auth tuning
	for _, e := range toBeWritten {
		ent := e.(entry)
		if dryRun == true {
			log.WithFields(log.Fields{
				"path":     ent.Path,
				"type":     ent.Type,
				"instance": instanceAddr,
			}).Info("[Dry Run] [Vault Auth] auth backend to be enabled")
		} else {
			err := vault.EnableAuthWithOptions(instanceAddr, ent.Path,
				&api.EnableAuthOptions{
					Type:        ent.Type,
					Description: ent.Description,
				})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func configureAuthMounts(instanceAddr string, entries []entry, dryRun bool) error {
	// configure auth mounts
	for _, e := range entries {
		if e.Settings != nil {
			if e.Type == "oidc" {
				err := setOidcClientSecret(instanceAddr, e.Settings)
				if err != nil {
					return err
				}
			} else if e.Type == "kubernetes" {
				err := setKubeCaCert(instanceAddr, e.Settings)
				if err != nil {
					return err
				}
			}
			for name, cfg := range e.Settings {
				path := filepath.Join("auth", e.Path, name)
				dataExists, err := vault.DataInSecret(instanceAddr, cfg, path, vault.KV_V1)
				if err != nil {
					return err
				}
				if !dataExists {
					if dryRun == true {
						log.WithField("path", path).WithField("type", e.Type).WithField("instance", instanceAddr).Info(
							"[Dry Run] [Vault Auth] auth backend configuration to be written")
					} else {
						err := vault.WriteSecret(instanceAddr, path, vault.KV_V1, cfg)
						if err != nil {
							return err
						}
						log.WithField("path", path).WithField("type", e.Type).WithField("instance", instanceAddr).Info(
							"[Vault Auth] auth backend successfully configured")
					}
				}
			}
		}
	}
	return nil
}

func disableAuth(instanceAddr string, toBeDeleted []vault.Item, dryRun bool) error {
	for _, e := range toBeDeleted {
		ent := e.(entry)
		if strings.HasPrefix(ent.Path, "token/") {
			continue
		}
		if dryRun == true {
			log.WithField("path", ent.Path).WithField("type", ent.Type).WithField("instance", instanceAddr).Info(
				"[Dry Run] [Vault Auth] auth backend to be disabled")
		} else {
			err := vault.DisableAuth(instanceAddr, ent.Path)
			if err != nil {
				return err
			}
			log.WithField("path", ent.Path).WithField("type", ent.Type).WithField("instance", instanceAddr).Info(
				"[Vault Auth] auth backend disabled")
		}
	}
	return nil
}

func asItems(xs []entry) (items []vault.Item) {
	items = make([]vault.Item, 0)
	for _, x := range xs {
		items = append(items, x)
	}
	return items
}

// retrieves client secret at vault location specified in oidc auth definition
// and overwrites oidc_client_secret within desired object's settings
func setOidcClientSecret(instanceAddr string, settings map[string]map[string]interface{}) error {
	// logic to check existence of keys before referencing is unnecessary due to schema validation
	cfg := settings["config"]
	engineVersion := cfg[vault.OIDC_CLIENT_SECRET_KV_VER].(string)
	location := cfg[vault.OIDC_CLIENT_SECRET].(map[interface{}]interface{})
	path := location["path"].(string)
	field := location["field"].(string)
	secret, err := vault.GetVaultSecretField(instanceAddr, path, field, engineVersion)
	if err != nil {
		return errors.New(fmt.Sprintf(
			"[Vault Auth] failed to retrieve `oidc_client_secret` for %s", instanceAddr))
	}
	cfg[vault.OIDC_CLIENT_SECRET] = secret
	delete(cfg, vault.OIDC_CLIENT_SECRET_KV_VER) // only used to obtain secret. do not include in reconcile
	return nil
}

// retrieves client secret from vault location specified in kubernetes auth definition
// and overwrites kubernetes_ca_cert within desired object's settings
func setKubeCaCert(instanceAddr string, settings map[string]map[string]interface{}) error {
	cfg := settings["config"]
	// ca cert is optional within kube auth config
	// if omitted from definition, proceeding assertion will fail
	location, ok := cfg[vault.KUBERNETES_CA_CERT].(map[interface{}]interface{})
	if !ok {
		return nil
	}
	engineVersion, exists := cfg[vault.KUBERNETES_CA_CERT_KV_VER].(string)
	// default to v2 when not specified
	if !exists {
		engineVersion = vault.KV_V2
	}
	path := location["path"].(string)
	field := location["field"].(string)
	cert, err := vault.GetVaultSecretField(instanceAddr, path, field, engineVersion)
	if err != nil {
		return errors.New(fmt.Sprintf(
			"[Vault Auth] failed to retrieve `kubernetes_ca_cert` for %s", instanceAddr))
	}
	cfg[vault.KUBERNETES_CA_CERT] = cert
	delete(cfg, vault.KUBERNETES_CA_CERT_KV_VER) // only used to obtain secret. do not include in reconcile
	return nil
}
