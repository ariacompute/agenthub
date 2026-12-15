// Pure state helpers for the model credential section of the register drawer.
//
// The dialog never receives a stored secret back from the server: it only
// knows api_key_configured. A direct key is write-only input; leaving it blank
// on edit keeps the saved key, typing a value replaces it, and the explicit
// clear action tells the server to remove it on save.

export function initialModelAuthMode(model) {
  if (!model) return 'env'
  if (model.api_key_mode === 'direct') return 'direct'
  if (model.api_key_mode === 'env') return 'env'
  if (String(model.api_key_env ?? '').trim()) return 'env'
  if (model.api_key_configured || String(model.api_key ?? '').trim()) return 'direct'
  return 'env'
}

export function switchModelAuthMode(model, nextMode) {
  const out = { ...(model ?? {}) }
  out.api_key_mode = nextMode === 'direct' ? 'direct' : 'env'
  if (nextMode === 'direct') {
    delete out.api_key_env
    delete out.clear_api_key
  } else {
    delete out.api_key
    // Switching back to the environment-variable mode drops a previously saved
    // direct key on the next save, even when the env variable is left blank.
    out.clear_api_key = true
  }
  return out
}

export function withModelApiKey(model, value) {
  const out = { ...(model ?? {}) }
  const raw = String(value ?? '')
  if (raw === '') {
    delete out.api_key
  } else {
    out.api_key = raw
    delete out.clear_api_key
  }
  return out
}

export function clearModelApiKey(model) {
  const out = { ...(model ?? {}) }
  delete out.api_key
  out.clear_api_key = true
  out.api_key_mode = 'env'
  return out
}

// prepareKindConfig strips read-only derived flags and inactive-mode fields
// before the kind_config is sent to the API. The write-only api_key and
// clear_api_key are kept only when the direct mode (or an explicit clear) is
// active.
export function prepareKindConfig(kindConfig, authMode) {
  const next = { ...(kindConfig ?? {}) }
  if (!next.model) return next
  const model = { ...next.model }
  delete model.api_key_configured
  if (authMode === 'direct') {
    delete model.api_key_env
  } else {
    delete model.api_key
  }
  if (model.api_key !== undefined && String(model.api_key).trim() === '') {
    delete model.api_key
  }
  if (model.clear_api_key) {
    // Clearing removes the stored key; leave direct mode in the same save so
    // the server is never asked to keep a keyless direct model.
    delete model.api_key
    model.api_key_mode = 'env'
  } else {
    model.api_key_mode = authMode === 'direct' ? 'direct' : 'env'
  }
  if (!model.clear_api_key) delete model.clear_api_key
  next.model = model
  return next
}
