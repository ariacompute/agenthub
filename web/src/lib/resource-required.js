// Required-field rules for the register drawer.
//
// The rules mirror the server's validation so the dialog marks and checks the
// same fields the API will reject. A field path is stable between the validator
// and the form inputs; FIELD_INPUT_IDS maps it to the control that receives
// focus after a failed save.
function text(value) {
  return String(value ?? '').trim()
}

export const FIELD_INPUT_IDS = {
  name: 'f-name',
  'model.endpoint': 'k-endpoint',
  'model.api_key': 'k-api-key',
  'mcp.command': 'k-command',
  'mcp.url': 'k-url',
  'mcp.credential_env': 'k-mcp-credential',
  'cli.command': 'k-cli-command',
}

export function fieldErrorId(path) {
  return `field-error-${String(path).replace(/[^a-z0-9]+/gi, '-')}`
}

function modelConfig(form) {
  return form?.kindConfig?.model ?? {}
}

function mcpConfig(form) {
  return form?.kindConfig?.mcp ?? {}
}

function cliConfig(form) {
  return form?.kindConfig?.cli ?? {}
}

function modelDirectKeyRequired(form, context) {
  const model = modelConfig(form)
  const saved = Boolean(context?.apiKeyConfigured ?? model.api_key_configured)
  const clearPending = Boolean(model.clear_api_key)
  return context?.modelAuthMode === 'direct' && !saved && !clearPending
}

// requiredFieldPaths returns the fields that currently carry a required marker,
// whether or not the user has filled them yet.
export function requiredFieldPaths(form, context = {}) {
  const paths = ['name']
  const kind = form?.kind
  if (kind === 'model') {
    const model = modelConfig(form)
    const mode = model.provider_mode || 'mock'
    if (mode === 'openai_compatible') {
      if (!text(form.endpoint)) paths.push('model.endpoint')
      if (context.modelAuthMode === 'direct' && modelDirectKeyRequired(form, context)) {
        paths.push('model.api_key')
      }
    }
  } else if (kind === 'mcp') {
    const mcp = mcpConfig(form)
    const transport = mcp.transport || form?.transport || 'streamable-http'
    if (transport === 'stdio') {
      paths.push('mcp.command')
    } else if (!text(form?.endpoint)) {
      paths.push('mcp.url')
    }
    if (text(mcp.auth_scheme)) paths.push('mcp.credential_env')
  } else if (kind === 'cli') {
    paths.push('cli.command')
  }
  return paths
}

function valueOf(form, path) {
  switch (path) {
    case 'name':
      return form?.name
    case 'model.endpoint':
      return modelConfig(form).endpoint
    case 'model.api_key':
      return modelConfig(form).api_key
    case 'mcp.command':
      return mcpConfig(form).command
    case 'mcp.url':
      return mcpConfig(form).url
    case 'mcp.credential_env':
      return mcpConfig(form).credential_env
    case 'cli.command':
      return cliConfig(form).command
    default:
      return ''
  }
}

// missingRequiredFields returns the required fields whose trimmed value is empty.
export function missingRequiredFields(form, context = {}) {
  return requiredFieldPaths(form, context).filter((path) => !text(valueOf(form, path)))
}
