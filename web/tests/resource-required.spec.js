import { describe, expect, it } from 'vitest'
import {
  FIELD_INPUT_IDS,
  fieldErrorId,
  missingRequiredFields,
  requiredFieldPaths,
} from '../src/lib/resource-required.js'

function form(overrides = {}) {
  return {
    kind: 'model',
    name: 'demo',
    endpoint: '',
    transport: '',
    kindConfig: {},
    ...overrides,
  }
}

describe('required field rules', () => {
  it('always requires a non-blank name', () => {
    expect(missingRequiredFields(form({ name: '   ' }))).toEqual(['name'])
    expect(missingRequiredFields(form({ name: ' demo ' }))).toEqual([])
    expect(requiredFieldPaths(form())[0]).toBe('name')
  })

  it('requires the effective endpoint for a real model provider', () => {
    const f = form({ kindConfig: { model: { provider_mode: 'openai_compatible' } } })
    expect(requiredFieldPaths(f)).toContain('model.endpoint')
    expect(missingRequiredFields(f)).toContain('model.endpoint')

    const kindEndpoint = form({
      kindConfig: { model: { provider_mode: 'openai_compatible', endpoint: 'https://x' } },
    })
    expect(missingRequiredFields(kindEndpoint)).toEqual([])

    const commonEndpoint = form({
      endpoint: 'https://x',
      kindConfig: { model: { provider_mode: 'openai_compatible' } },
    })
    expect(requiredFieldPaths(commonEndpoint)).not.toContain('model.endpoint')
    expect(missingRequiredFields(commonEndpoint)).toEqual([])
  })

  it('does not require kind fields in mock mode', () => {
    const f = form({ kindConfig: { model: { provider_mode: 'mock' } } })
    expect(requiredFieldPaths(f)).toEqual(['name'])
    expect(missingRequiredFields(f)).toEqual([])

    const implicit = form({ kindConfig: { model: {} } })
    expect(requiredFieldPaths(implicit)).toEqual(['name'])
    expect(missingRequiredFields(implicit)).toEqual([])
  })

  it('requires a direct API key only when no saved key or clear is in play', () => {
    const base = form({
      kind: 'model',
      kindConfig: { model: { provider_mode: 'openai_compatible', endpoint: 'https://x' } },
    })
    const context = { modelAuthMode: 'direct', apiKeyConfigured: false }
    expect(requiredFieldPaths(base, context)).toContain('model.api_key')
    expect(missingRequiredFields(base, context)).toContain('model.api_key')

    const filled = form({
      ...base,
      kindConfig: {
        model: { ...base.kindConfig.model, api_key: 'sk-new' },
      },
    })
    expect(missingRequiredFields(filled, context)).toEqual([])

    const blank = form({
      ...base,
      kindConfig: { model: { ...base.kindConfig.model, api_key: '   ' } },
    })
    expect(missingRequiredFields(blank, context)).toEqual(['model.api_key'])

    const saved = form({
      ...base,
      kindConfig: {
        model: { ...base.kindConfig.model, api_key_configured: true },
      },
    })
    expect(requiredFieldPaths(saved, { modelAuthMode: 'direct', apiKeyConfigured: true })).not.toContain(
      'model.api_key',
    )
    expect(missingRequiredFields(saved, { modelAuthMode: 'direct', apiKeyConfigured: true })).toEqual([])

    const clearing = form({
      ...base,
      kindConfig: {
        model: { ...base.kindConfig.model, clear_api_key: true },
      },
    })
    expect(missingRequiredFields(clearing, context)).toEqual([])

    expect(requiredFieldPaths(base, { modelAuthMode: 'env', apiKeyConfigured: false })).not.toContain(
      'model.api_key',
    )

    // The context flag is optional: the saved flag on the model is the fallback.
    expect(requiredFieldPaths(saved, { modelAuthMode: 'direct' })).not.toContain('model.api_key')
    expect(requiredFieldPaths(base, { modelAuthMode: 'direct' })).toContain('model.api_key')
  })

  it('requires MCP command, URL, and token env according to transport and auth', () => {
    const stdio = form({ kind: 'mcp', kindConfig: { mcp: { transport: 'stdio' } } })
    expect(missingRequiredFields(stdio)).toEqual(['mcp.command'])

    const http = form({ kind: 'mcp', kindConfig: { mcp: {} } })
    expect(missingRequiredFields(http)).toEqual(['mcp.url'])

    const commonUrl = form({ kind: 'mcp', endpoint: 'https://mcp.test', kindConfig: { mcp: {} } })
    expect(requiredFieldPaths(commonUrl)).not.toContain('mcp.url')
    expect(missingRequiredFields(commonUrl)).toEqual([])

    const commonStdio = form({ kind: 'mcp', transport: 'stdio', kindConfig: { mcp: {} } })
    expect(missingRequiredFields(commonStdio)).toEqual(['mcp.command'])

    const explicitStdio = form({
      kind: 'mcp',
      transport: 'streamable-http',
      kindConfig: { mcp: { transport: 'stdio' } },
    })
    expect(missingRequiredFields(explicitStdio)).toEqual(['mcp.command'])
    expect(requiredFieldPaths(explicitStdio)).not.toContain('mcp.url')

    const blankEndpoint = form({ kind: 'mcp', endpoint: '   ', kindConfig: { mcp: {} } })
    expect(missingRequiredFields(blankEndpoint)).toEqual(['mcp.url'])

    const authed = form({
      kind: 'mcp',
      endpoint: 'https://mcp.test',
      kindConfig: { mcp: { auth_scheme: 'bearer' } },
    })
    expect(missingRequiredFields(authed)).toEqual(['mcp.credential_env'])

    const authedFilled = form({
      kind: 'mcp',
      endpoint: 'https://mcp.test',
      kindConfig: { mcp: { auth_scheme: 'bearer', credential_env: 'MCP_TOKEN' } },
    })
    expect(missingRequiredFields(authedFilled)).toEqual([])

    const blankScheme = form({
      kind: 'mcp',
      endpoint: 'https://mcp.test',
      kindConfig: { mcp: { auth_scheme: '   ', credential_env: '' } },
    })
    expect(missingRequiredFields(blankScheme)).toEqual([])
  })

  it('requires a CLI command and nothing kind-specific for agent, skill or custom', () => {
    expect(missingRequiredFields(form({ kind: 'cli', kindConfig: { cli: {} } }))).toEqual(['cli.command'])
    expect(missingRequiredFields(form({ kind: 'cli', kindConfig: {} }))).toEqual(['cli.command'])
    expect(missingRequiredFields(form({ kind: 'mcp', kindConfig: {} }))).toEqual(['mcp.url'])
    for (const kind of ['agent', 'skill', 'custom']) {
      expect(missingRequiredFields(form({ kind, kindConfig: {} }))).toEqual([])
    }
  })

  it('maps every validated path to a focusable input id', () => {
    const paths = [
      'name',
      'model.endpoint',
      'model.api_key',
      'mcp.command',
      'mcp.url',
      'mcp.credential_env',
      'cli.command',
    ]
    for (const path of paths) {
      expect(FIELD_INPUT_IDS[path], path).toBeTruthy()
    }
    expect(fieldErrorId('name')).toBe('field-error-name')
    expect(fieldErrorId('model.api_key')).toBe('field-error-model-api-key')
    expect(fieldErrorId('mcp.credential_env')).toBe('field-error-mcp-credential-env')
  })
})
