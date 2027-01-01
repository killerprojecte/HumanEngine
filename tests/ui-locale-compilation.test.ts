import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

function flattenKeys(obj: Record<string, unknown>, prefix = ''): string[] {
  const keys: string[] = []
  for (const [k, v] of Object.entries(obj)) {
    const full = prefix ? `${prefix}.${k}` : k
    if (v && typeof v === 'object' && !Array.isArray(v)) {
      keys.push(...flattenKeys(v as Record<string, unknown>, full))
    } else {
      keys.push(full)
    }
  }
  return keys.sort()
}

test('all three i18n locales maintain key parity and escape Intlify special tokens', () => {
  const locales = ['en', 'zh-CN', 'zh-TW'].map((code) => ({
    code,
    data: JSON.parse(readFileSync(`i18n/locales/${code}.json`, 'utf8')) as Record<string, unknown>,
  }))
  const baseline = flattenKeys(locales[0]!.data)
  for (const entry of locales.slice(1)) {
    assert.deepEqual(flattenKeys(entry.data), baseline, `locale key mismatch in ${entry.code}`)
  }
  const checkStrings = (node: unknown, path: string) => {
    if (typeof node === 'string') {
      // Unescaped bare @ followed by identifier triggers linked-message AST errors in vue-i18n
      const stripped = node.replace(/\{'@'\}/g, '')
      assert.equal(/@[a-zA-Z]/.test(stripped), false, `unescaped @ in ${path}: ${node}`)
      return
    }
    if (node && typeof node === 'object') {
      for (const [k, v] of Object.entries(node)) checkStrings(v, `${path}.${k}`)
    }
  }
  for (const entry of locales) checkStrings(entry.data, entry.code)
})
