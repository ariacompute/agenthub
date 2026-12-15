// The backend only ever returns machine readable codes. This module maps them
// onto localised copy keys; a code with no translation falls back to the code
// itself so a server string is never shown as if it were prose.
import { useCopy } from './use-copy.js'

// Exported for the guard test: the mapping and the copy table must stay the
// same size, or a code silently degrades to its machine spelling.
export const CODE_KEYS = {
  bad_request: 'badRequest',
  unauthorized: 'unauthorized',
  not_found: 'notFound',
  method_not_allowed: 'methodNotAllowed',
  payload_too_large: 'payloadTooLarge',
  internal_error: 'internalError',
  // Written by the middleware as a bare body rather than through httputil, so
  // no typed constructor ever saw them; without these keys the console printed
  // the machine spelling on a 429 or a cross-origin refusal.
  rate_limited: 'rateLimited',
  csrf_origin_mismatch: 'csrfOriginMismatch',
  invalid_kind: 'invalidKind',
  invalid_health: 'invalidHealth',
  invalid_transport: 'invalidTransport',
  invalid_entry: 'invalidEntry',
  resource_not_found: 'resourceNotFound',
  resource_already_exists: 'resourceAlreadyExists',
  cli_command_not_allowed: 'cliCommandNotAllowed',
  adapter_timeout: 'adapterTimeout',
  resource_unreachable: 'resourceUnreachable',
  // Outbound A2A. The peer answered and refused; that is a different class from
  // unreachable, and the operator's next step is different too.
  a2a_remote_error: 'a2aRemoteError',
  a2a_insufficient_scope: 'a2aInsufficientScope',
  unknown_kind: 'unknownKind',
  task_not_found: 'taskNotFound',
  invalid_state_transition: 'invalidStateTransition',
  no_resource_available: 'noResourceAvailable',
  task_not_resumable: 'taskNotResumable',
  invalid_flow: 'invalidFlow',
  parse_error: 'parseError',
  invalid_request: 'invalidRequest',
  method_not_found: 'methodNotFound',
  invalid_params: 'invalidParams',
  task_not_cancelable: 'taskNotCancelable',
  push_notification_not_supported: 'pushNotificationNotSupported',
  unsupported_operation: 'unsupportedOperation',
  // Identity and authorization.
  unauthenticated: 'unauthenticated',
  forbidden: 'forbidden',
  invalid_credentials: 'invalidCredentials',
  email_taken: 'emailTaken',
  weak_password: 'weakPassword',
  invalid_email: 'invalidEmail',
  user_disabled: 'userDisabled',
  password_required: 'passwordRequired',
  session_expired: 'sessionExpired',
  oauth_not_configured: 'oauthNotConfigured',
  oauth_state_mismatch: 'oauthStateMismatch',
  oauth_failed: 'oauthFailed',
  oauth_no_email: 'oauthNoEmail',
  role_already_exists: 'roleAlreadyExists',
  group_already_exists: 'groupAlreadyExists',
  builtin_role: 'builtinRole',
  unknown_permission: 'unknownPermission',
  invalid_grant: 'invalidGrant',
  // Database checkpoints and restores. Each of these names a guardrail that
  // stopped an operation, which is worth more to an operator than a generic
  // failure: none of them means the database is in an unknown state.
  backups_disabled: 'backupsDisabled',
  backup_not_found: 'backupNotFound',
  backup_in_progress: 'backupInProgress',
  backup_interrupted: 'backupInterrupted',
  backup_engine_unavailable: 'backupEngineUnavailable',
  backup_engine_failed: 'backupEngineFailed',
  backup_checksum_mismatch: 'backupChecksumMismatch',
  backup_schema_mismatch: 'backupSchemaMismatch',
  backup_schedule_invalid: 'backupScheduleInvalid',
  backup_invalid_archive: 'backupInvalidArchive',
  backup_table_guarded: 'backupTableGuarded',
  backup_failed: 'backupFailed',
  restore_confirm_required: 'restoreConfirmRequired',
  restore_busy: 'restoreBusy',
  restore_in_progress: 'restoreInProgress',
  restore_failed: 'restoreFailed',
  api_key_not_found: 'apiKeyNotFound',
  api_key_invalid_scope: 'apiKeyInvalidScope',
  api_key_expired: 'apiKeyExpired',
  api_key_revoked: 'apiKeyRevoked',
  api_key_name_required: 'apiKeyNameRequired',
  // Collaboration, routing and execution. These arrived with channels,
  // connectors, speech, the router and the sandbox control plane; leaving them
  // unmapped made the console print the machine code at the operator.
  account_locked: 'accountLocked',
  channel_disabled: 'channelDisabled',
  channel_not_found: 'channelNotFound',
  channel_signature_missing: 'channelSignatureMissing',
  channel_signature_invalid: 'channelSignatureInvalid',
  channel_timestamp_expired: 'channelTimestampExpired',
  channel_payload_invalid: 'channelPayloadInvalid',
  delivery_failed: 'deliveryFailed',
  delivery_not_found: 'deliveryNotFound',
  delivery_not_retryable: 'deliveryNotRetryable',
  connector_not_found: 'connectorNotFound',
  connector_action_denied: 'connectorActionDenied',
  connector_policy_off: 'connectorPolicyOff',
  audio_too_large: 'audioTooLarge',
  audio_unsupported: 'audioUnsupported',
  audio_transcribe_failed: 'audioTranscribeFailed',
  speech_disabled: 'speechDisabled',
  computer_not_found: 'computerNotFound',
  schedule_not_found: 'scheduleNotFound',
  schedule_invalid: 'scheduleInvalid',
  skill_distill_disabled: 'skillDistillDisabled',
  feature_unavailable: 'featureUnavailable',
  router_ticket_not_found: 'routerTicketNotFound',
  router_trigger_not_found: 'routerTriggerNotFound',
  router_thread_not_found: 'routerThreadNotFound',
  router_ticket_closed: 'routerTicketClosed',
  router_handback_exhausted: 'routerHandbackExhausted',
  router_policy_invalid: 'routerPolicyInvalid',
  router_resource_unset: 'routerResourceUnset',
  sandbox_disabled: 'sandboxDisabled',
  sandbox_unsupported: 'sandboxUnsupported',
  sandbox_unknown_provider: 'sandboxUnknownProvider',
  sandbox_policy_denied: 'sandboxPolicyDenied',
  sandbox_timeout: 'sandboxTimeout',
  sandbox_lease_lost: 'sandboxLeaseLost',
  sandbox_limit_reached: 'sandboxLimitReached',
  sandbox_node_offline: 'sandboxNodeOffline',
  sandbox_not_found: 'sandboxNotFound',
  // Registry lifecycle, model providers, connector approvals, shared files and
  // upstream catalogue pulls. The Go side has returned these since those
  // features landed, but they were missing here, so the console printed the
  // machine spelling. tests/error-codes-contract.spec.js now pins this table
  // against the Go literals in both directions.
  invalid_kind_config: 'invalidKindConfig',
  invalid_namespace: 'invalidNamespace',
  // Distinct from invalid_state_transition: this one is a resource's lifecycle
  // (draft → pending → approved …), not an A2A task in the wrong state.
  invalid_status_transition: 'resourceStatusTransition',
  invalid_visibility: 'invalidVisibility',
  invalid_registry_source: 'invalidRegistrySource',
  registry_sync_in_flight: 'registrySyncInFlight',
  model_provider_malformed: 'modelProviderMalformed',
  model_provider_unauthorized: 'modelProviderUnauthorized',
  model_provider_credential_unavailable: 'modelProviderCredentialUnavailable',
  credential_encryption_unavailable: 'credentialEncryptionUnavailable',
  connector_approval_closed: 'connectorApprovalClosed',
  connector_approval_not_found: 'connectorApprovalNotFound',
  empty_message: 'emptyMessage',
  files_disabled: 'filesDisabled',
  file_not_found: 'fileNotFound',
  file_too_large: 'fileTooLarge',
  file_unsupported: 'fileUnsupported',
  file_store_error: 'fileStoreError',
  sandbox_capability_unavailable: 'sandboxCapabilityUnavailable',
  upstream_unreachable: 'upstreamUnreachable',
  upstream_malformed: 'upstreamMalformed',
  upstream_credentials_missing: 'upstreamCredentialsMissing',
  // Persona knowledge ingest: a chunk the corpus refuses, and a delete that
  // names an entry the caller does not own.
  knowledge_invalid: 'knowledgeInvalid',
  knowledge_not_found: 'knowledgeNotFound',
}

/** Returns the localised message for a machine readable code. */
export function errorMessage(code) {
  if (!code) return ''
  const { t } = useCopy('errors')
  const key = CODE_KEYS[code]
  const message = key ? t(key) : ''
  return message || code
}
