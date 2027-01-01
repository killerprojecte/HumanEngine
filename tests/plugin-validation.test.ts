import assert from 'node:assert/strict'
import test from 'node:test'
import {
  getSnowLumaIssues,
  getWebSearchIssues,
  isPluginStartupErrorCode,
} from '../app/utils/plugin-validation.ts'

test('V2 builtin plugin validators catch scheme, port, and HTML opt-in issues', () => {
  const snowIssues = getSnowLumaIssues({ transport: 'http', url: 'ws://127.0.0.1:3000', accountId: '' })
  assert.equal(snowIssues.some((i) => i.field === 'accountId' && i.reason === 'required'), true)
  assert.equal(snowIssues.some((i) => i.field === 'url' && i.reason === 'http_scheme_required'), true)
  assert.equal(snowIssues.some((i) => i.field === 'eventPort' && i.reason === 'required'), true)
  const webIssues = getWebSearchIssues({ provider: 'bing', allowExperimentalHtml: false })
  assert.equal(webIssues.length, 1)
  assert.equal(isPluginStartupErrorCode('credential_not_configured'), true)
  assert.equal(isPluginStartupErrorCode('arbitrary_raw_error'), false)
})
