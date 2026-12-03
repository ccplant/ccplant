import { describe, expect, it } from 'vitest'
import { buildSecretPayload, buildSecretValuePatch, type SecretEntry } from '../SecretsSection'

describe('buildSecretPayload', () => {
  it('maps environment, file, and arbitrary key/value usages to the API payload', () => {
    const entries: SecretEntry[] = [
      { type: 'env', key: '', target: ' API_TOKEN ', value: 'env-value', permissions: '0600' },
      { type: 'file', key: '', target: ' .config/service/credential ', value: 'file-value', permissions: '0400' },
      { type: 'kv', key: ' bot-token ', target: '', value: 'kv-value', permissions: '0600' },
    ]

    expect(buildSecretPayload(' Runtime secrets ', entries)).toEqual({
      name: 'Runtime secrets',
      values: { API_TOKEN: 'env-value', '.config/service/credential': 'file-value', 'bot-token': 'kv-value' },
      projections: [
        { key: 'API_TOKEN', type: 'env', env_name: 'API_TOKEN' },
        { key: '.config/service/credential', type: 'file', path: '.config/service/credential', permissions: '0400' },
      ],
    })
  })
})

describe('buildSecretValuePatch', () => {
  it('omits unchanged values, updates supplied values, adds keys, and encodes deletions as null', () => {
    expect(buildSecretValuePatch([
      { key: 'unchanged', value: '', existing: true, deleted: false },
      { key: ' replace ', value: 'new-secret', existing: true, deleted: false },
      { key: 'remove', value: '', existing: true, deleted: true },
      { key: ' added ', value: 'added-secret', existing: false, deleted: false },
    ])).toEqual({ replace: 'new-secret', remove: null, added: 'added-secret' })
  })
})
