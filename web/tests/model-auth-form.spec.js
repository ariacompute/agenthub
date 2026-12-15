import { describe, expect, it } from 'vitest'
import {
  clearModelApiKey,
  initialModelAuthMode,
  prepareKindConfig,
  switchModelAuthMode,
  withModelApiKey,
} from '../src/lib/model-auth-form.js'

describe('model credential form helpers', () => {
  it('infers the auth mode from saved config', () => {
    expect(initialModelAuthMode(undefined)).toBe('env')
    expect(initialModelAuthMode({})).toBe('env')
    expect(initialModelAuthMode({ api_key_mode: 'direct' })).toBe('direct')
    expect(initialModelAuthMode({ api_key_mode: 'env', api_key_configured: true })).toBe('env')
    expect(initialModelAuthMode({ api_key_env: 'OPENAI_API_KEY' })).toBe('env')
    expect(initialModelAuthMode({ api_key_env: '   ', api_key: '   ' })).toBe('env')
    expect(initialModelAuthMode({ api_key_env: '   ', api_key_configured: true })).toBe('direct')
    expect(initialModelAuthMode({ api_key_configured: true })).toBe('direct')
    expect(initialModelAuthMode({ api_key: 'sk-unsaved' })).toBe('direct')
  })

  it('cleans the inactive mode when switching', () => {
    const env = switchModelAuthMode(
      { provider_mode: 'openai_compatible', api_key_env: 'KEY', api_key_configured: true },
      'direct',
    )
    expect(env.api_key_env).toBeUndefined()
    expect(env.clear_api_key).toBeUndefined()
    expect(env.api_key_mode).toBe('direct')

    const empty = switchModelAuthMode(undefined, 'direct')
    expect(empty).toEqual({ api_key_mode: 'direct' })

    const direct = switchModelAuthMode(
      { provider_mode: 'openai_compatible', api_key: 'sk', api_key_env: '', api_key_configured: true },
      'env',
    )
    expect(direct.api_key).toBeUndefined()
    expect(direct.clear_api_key).toBe(true)
    expect(direct.api_key_mode).toBe('env')
  })

  it('replaces, preserves and clears a direct key', () => {
    const typed = withModelApiKey({ clear_api_key: true }, 'sk-new')
    expect(typed.api_key).toBe('sk-new')
    expect(typed.clear_api_key).toBeUndefined()

    const emptied = withModelApiKey(typed, '')
    expect(emptied.api_key).toBeUndefined()

    const cleared = clearModelApiKey({ api_key: 'sk-old', api_key_configured: true })
    expect(cleared.api_key).toBeUndefined()
    expect(cleared.clear_api_key).toBe(true)
    expect(cleared.api_key_mode).toBe('env')

    // Nullish inputs fall back to empty descriptors instead of throwing.
    expect(withModelApiKey(undefined, undefined)).toEqual({})
    expect(withModelApiKey(null, null)).toEqual({})
    expect(clearModelApiKey(undefined)).toEqual({ clear_api_key: true, api_key_mode: 'env' })
  })

  it('strips read-only and inactive fields before saving', () => {
    const direct = prepareKindConfig(
      {
        model: {
          provider_mode: 'openai_compatible',
          api_key_configured: true,
          api_key: ' sk-new ',
          api_key_env: 'OLD_ENV',
        },
      },
      'direct',
    )
    expect(direct.model.api_key_configured).toBeUndefined()
    expect(direct.model.api_key_env).toBeUndefined()
    expect(direct.model.api_key).toBe(' sk-new ')
    expect(direct.model.api_key_mode).toBe('direct')

    const env = prepareKindConfig(
      {
        model: {
          provider_mode: 'openai_compatible',
          api_key: 'sk-dropped',
          api_key_configured: true,
          api_key_env: 'OPENAI_API_KEY',
          clear_api_key: true,
        },
      },
      'env',
    )
    expect(env.model.api_key).toBeUndefined()
    expect(env.model.api_key_configured).toBeUndefined()
    expect(env.model.clear_api_key).toBe(true)
    expect(env.model.api_key_env).toBe('OPENAI_API_KEY')
    expect(env.model.api_key_mode).toBe('env')
  })

  it('sends env mode when clearing a pending key', () => {
    const prepared = prepareKindConfig(
      { model: { provider_mode: 'openai_compatible', api_key: 'sk-old', clear_api_key: true } },
      'direct',
    )
    expect(prepared.model.api_key).toBeUndefined()
    expect(prepared.model.clear_api_key).toBe(true)
    expect(prepared.model.api_key_mode).toBe('env')
  })

  it('drops blank direct keys and false clear flags', () => {
    const prepared = prepareKindConfig(
      { model: { provider_mode: 'openai_compatible', api_key: '   ', clear_api_key: false } },
      'direct',
    )
    expect(prepared.model.api_key).toBeUndefined()
    expect(prepared.model.clear_api_key).toBeUndefined()
    expect(prepared.model.api_key_mode).toBe('direct')

    const envMode = prepareKindConfig(
      { model: { provider_mode: 'openai_compatible', api_key_env: 'OPENAI_API_KEY' } },
      'env',
    )
    expect(envMode.model.api_key_mode).toBe('env')
    expect(envMode.model.api_key_env).toBe('OPENAI_API_KEY')
  })

  it('does not mutate the input descriptors', () => {
    const model = {
      provider_mode: 'openai_compatible',
      api_key_env: 'OLD_ENV',
      api_key_configured: true,
    }
    const original = { ...model }
    switchModelAuthMode(model, 'direct')
    withModelApiKey(model, 'sk-new')
    clearModelApiKey(model)
    prepareKindConfig({ model }, 'direct')
    expect(model).toEqual(original)
  })

  it('leaves descriptors without a model untouched', () => {
    expect(prepareKindConfig(null, 'direct')).toEqual({})
    expect(prepareKindConfig(undefined, 'env')).toEqual({})
    const cli = { cli: { command: 'echo' } }
    expect(prepareKindConfig(cli, 'env')).toEqual(cli)
    expect(prepareKindConfig(cli, 'env')).not.toBe(cli)
  })
})
