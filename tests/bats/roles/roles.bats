#!/usr/bin/env bats

load ../helpers

@test "test vault-manager manage roles" {
    #
    # CASE: create roles
    #
    export GRAPHQL_QUERY_FILE=/tests/fixtures/roles/enable_vault_roles.graphql
    run vault-manager
    [ "$status" -eq 0 ]
    # check vault-manager output
    [[ "${output}" == *"[Vault Role] role is successfully written"*"instance=\"${PRIMARY_VAULT_URL}\""*"path=auth/approle/role/app-interface"*"type=approle"* ]]
    [[ "${output}" == *"[Vault Role] role is successfully written"*"instance=\"${PRIMARY_VAULT_URL}\""*"path=auth/approle/role/vault_manager"*"type=approle"* ]]
    [[ "${output}" == *"[Vault Role] role is successfully written"*"instance=\"${SECONDARY_VAULT_URL}\""*"path=auth/approle/role/app-interface"*"type=approle"* ]]
    [[ "${output}" == *"[Vault Role] role is successfully written"*"instance=\"${SECONDARY_VAULT_URL}\""*"path=auth/approle/role/vault_manager"*"type=approle"* ]]
    [[ "${output}" == *"[Vault Role] role is successfully written"*"instance=\"${PRIMARY_VAULT_URL}\""*"path=auth/jwt/role/default"*"type=jwt"* ]]

    # check approles created
    run vault list -address="${PRIMARY_VAULT_URL}" auth/approle/role
    [ "$status" -eq 0 ]
    [[ "${output}" == *"app-interface"* ]]
    [[ "${output}" == *"vault_manager"* ]]

    # check approle config
    run vault read -address="${PRIMARY_VAULT_URL}" auth/approle/role/app-interface
    [ "$status" -eq 0 ]
    [[ "${output}" == *"token_num_uses"*"0"* ]]
    [[ "${output}" == *"token_ttl"*"30m"* ]]
    [[ "${output}" == *"token_max_ttl"*"30m"* ]]
    [[ "${output}" == *"policies"*"[app-interface-approle-policy app-sre-policy]"* ]]
    [[ "${output}" == *"period"*"0s"* ]]
    [[ "${output}" == *"secret_id_ttl"*"0s"* ]]
    [[ "${output}" == *"secret_id_num_uses"*"0"* ]]
    [[ "${output}" == *"bind_secret_id"*"true"* ]]
    [[ "${output}" == *"local_secret_ids"*"false"* ]]
    [[ "${output}" == *"token_bound_cidrs"*"[]"* ]]
    [[ "${output}" == *"secret_id_bound_cidrs"*"[]"* ]]
    [[ "${output}" == *"token_type"*"default"* ]]
    # check approle config
    run vault read -address="${PRIMARY_VAULT_URL}" auth/approle/role/vault_manager
    [ "$status" -eq 0 ]
    [[ "${output}" == *"token_num_uses"*"0"* ]]
    [[ "${output}" == *"token_ttl"*"30m"* ]]
    [[ "${output}" == *"token_max_ttl"*"30m"* ]]
    [[ "${output}" == *"policies"*"[vault-oidc-app-sre-policy]"* ]]
    [[ "${output}" == *"period"*"0s"* ]]
    [[ "${output}" == *"secret_id_ttl"*"0s"* ]]
    [[ "${output}" == *"secret_id_num_uses"*"0"* ]]
    [[ "${output}" == *"bind_secret_id"*"true"* ]]
    [[ "${output}" == *"local_secret_ids"*"false"* ]]
    [[ "${output}" == *"token_bound_cidrs"*"[]"* ]]
    [[ "${output}" == *"secret_id_bound_cidrs"*"[]"* ]]
    [[ "${output}" == *"token_type"*"default"* ]]

    # check jwt auth backend and role on the primary instance.
    # the jwt role is declared with the oidc options variant: token_policies
    # must be written as policy names and bound_claims/claim_mappings as
    # maps, exercising the jwt role normalization.
    run vault auth list -address="${PRIMARY_VAULT_URL}"
    [ "$status" -eq 0 ]
    [[ "${output}" == *"jwt/"* ]]
    run vault read -address="${PRIMARY_VAULT_URL}" auth/jwt/role/default
    [ "$status" -eq 0 ]
    [[ "${output}" == *"role_type"*"jwt"* ]]
    [[ "${output}" == *"token_policies"*"[app-sre-policy]"* ]]
    [[ "${output}" == *"bound_claims"*"map[job_project_id:42 pipeline_source:merge_request_event]"* ]]
    [[ "${output}" == *"claim_mappings"*"map[foo:bar]"* ]]
    [[ "${output}" == *"bound_audiences"*"[https://vault.example.com]"* ]]
    [[ "${output}" == *"user_claim"*"user_email"* ]]
    [[ "${output}" == *"token_ttl"*"10m"* ]]
    [[ "${output}" == *"token_max_ttl"*"30m"* ]]
    # check jwt auth backend config: the aliased graphql fields must be
    # written under the Vault API names, with the static validation keys
    # and the optional-attribute defaults
    run vault read -address="${PRIMARY_VAULT_URL}" auth/jwt/config
    [ "$status" -eq 0 ]
    [[ "${output}" == *"jwt_validation_pubkeys"*"BEGIN PUBLIC KEY"* ]]
    [[ "${output}" == *"default_role"* ]]
    [[ "${output}" == *"oidc_discovery_url"* ]]
    [[ "${output}" == *"jwks_url"* ]]

    # run same tests against secondary instance
    export VAULT_ADDR=${SECONDARY_VAULT_URL}

    # check approles created
    run vault list auth/approle/role
    [ "$status" -eq 0 ]
    [[ "${output}" == *"app-interface"* ]]
    [[ "${output}" == *"vault_manager"* ]]

    # check approle config
    run vault read auth/approle/role/app-interface
    [ "$status" -eq 0 ]
    [[ "${output}" == *"token_num_uses"*"0"* ]]
    [[ "${output}" == *"token_ttl"*"30m"* ]]
    [[ "${output}" == *"token_max_ttl"*"30m"* ]]
    [[ "${output}" == *"policies"*"[app-interface-approle-policy]"* ]]
    [[ "${output}" == *"period"*"0s"* ]]
    [[ "${output}" == *"secret_id_ttl"*"0s"* ]]
    [[ "${output}" == *"secret_id_num_uses"*"0"* ]]
    [[ "${output}" == *"bind_secret_id"*"true"* ]]
    [[ "${output}" == *"local_secret_ids"*"false"* ]]
    [[ "${output}" == *"token_bound_cidrs"*"[]"* ]]
    [[ "${output}" == *"secret_id_bound_cidrs"*"[]"* ]]
    [[ "${output}" == *"token_type"*"default"* ]]
    # check approle config
    run vault read auth/approle/role/vault_manager
    [ "$status" -eq 0 ]
    [[ "${output}" == *"token_num_uses"*"0"* ]]
    [[ "${output}" == *"token_ttl"*"30m"* ]]
    [[ "${output}" == *"token_max_ttl"*"30m"* ]]
    [[ "${output}" == *"policies"*"[vault-oidc-app-sre-policy]"* ]]
    [[ "${output}" == *"period"*"0s"* ]]
    [[ "${output}" == *"secret_id_ttl"*"0s"* ]]
    [[ "${output}" == *"secret_id_num_uses"*"0"* ]]
    [[ "${output}" == *"bind_secret_id"*"true"* ]]
    [[ "${output}" == *"local_secret_ids"*"false"* ]]
    [[ "${output}" == *"token_bound_cidrs"*"[]"* ]]
    [[ "${output}" == *"secret_id_bound_cidrs"*"[]"* ]]
    [[ "${output}" == *"token_type"*"default"* ]]

    export VAULT_ADDR=${PRIMARY_VAULT_URL}
    # Note: rerun_check will skip for Vault 1.14.x due to API compatibility issue
    # with role comparison logic. See helpers.bash for details.
    rerun_check
}
