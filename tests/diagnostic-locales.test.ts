import assert from 'node:assert/strict'
import test from 'node:test'
import { diagnosticLocale, localizedError } from '../app/utils/diagnostics/flow-catalog.ts'

test('diagnostic catalogs resolve zh-CN, zh-TW, and en cleanly', () => {
  assert.equal(diagnosticLocale('zh-CN'), 'zh-CN')
  assert.equal(diagnosticLocale('zh-TW'), 'zh-TW')
  assert.equal(diagnosticLocale('en-US'), 'en')
  for (const loc of ['zh-CN', 'zh-TW', 'en'] as const) {
    const httpErr = localizedError('provider_http_502', loc)
    assert.equal(Boolean(httpErr.summary && httpErr.advice), true)
    const fallback = localizedError('unclassified_custom_code', loc)
    assert.equal(Boolean(fallback.summary && fallback.advice), true)
  }
})
