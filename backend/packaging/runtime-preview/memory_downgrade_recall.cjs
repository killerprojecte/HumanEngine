// One signed loopback event. No model or external SnowLuma service is used.
const assert = require('node:assert/strict')
const { createHash, createHmac } = require('node:crypto')
const { readFileSync } = require('node:fs')
const { createServer } = require('node:http')
const { DatabaseSync } = require('node:sqlite')
const { once } = require('node:events')
const { setTimeout: delay } = require('node:timers/promises')
const { join } = require('node:path')
const { scene, source, actionPort, eventPort, token, eventToken, candidatePackage, b, d } = JSON.parse(readFileSync(0, 'utf8'))

async function read(path) {
  const response = await fetch('http://127.0.0.1:' + process.argv[1] + '/api/' + path, {
    headers: { Authorization: 'Bearer ' + process.env.HUMANENGINE_ADMIN_TOKEN },
    signal: AbortSignal.timeout(5000),
  })
  assert.equal(response.status, 200)
  return response.json()
}

async function connectedPackage({ root, manifest, artifact }) {
  // The external-only host reports image-supplied packages as builtin, too.
  const sha = bytes => createHash('sha256').update(bytes).digest('hex')
  const raw = readFileSync(join(root, 'snowluma-http.v2.json'))
  assert.equal(sha(raw), manifest)
  const pkg = JSON.parse(raw)
  assert.equal(pkg.id, 'snowluma')
  assert.equal(pkg.apiVersion, 2)
  assert.deepEqual(pkg.adapter, { id: 'snowluma', wire: 'onebot11-forward-1' })
  assert.equal(pkg.artifact, 'snowluma-http.wasm')
  assert.equal(pkg.artifactSha256, artifact)
  assert.equal(sha(readFileSync(join(root, pkg.artifact))), artifact)
  const plugins = (await read('plugins')).filter(row => row.id === pkg.id)
  assert.equal(plugins.length, 1)
  const [active] = plugins
  assert.ok(active.enabled && active.builtin && active.apiVersion === pkg.apiVersion && active.version === pkg.version)
  const { adapters } = await read('status')
  assert.deepEqual(adapters, [{ id: pkg.adapter.id, status: 'connected' }])
  return adapters[0].id
}

async function enable(enabled) {
  const response = await fetch('http://127.0.0.1:' + process.argv[1] + '/api/plugins/snowluma/enabled', {
    method: 'PUT', body: JSON.stringify({ enabled }), signal: AbortSignal.timeout(20000),
    headers: { 'Content-Type': 'application/json', Authorization: 'Bearer ' + process.env.HUMANENGINE_ADMIN_TOKEN },
  })
  assert.equal(response.status, 200)
  assert.equal((await response.json()).ok, true)
}

async function run() {
  let login = false
  const mock = createServer((req, res) => {
    req.resume()
    const data = {
      '/get_login_info': { user_id: 42 },
      '/get_group_info': { group_id: 900, group_name: 'Synthetic recall group' },
      '/get_group_msg_history': { messages: [] },
    }[req.url]
    if (req.method !== 'POST' || req.headers.authorization !== 'Bearer ' + token || !data) {
      return res.writeHead(400).end()
    }
    if (req.url === '/get_login_info') login = true
    res.writeHead(200, { 'Content-Type': 'application/json' })
      .end(JSON.stringify({ status: 'ok', retcode: 0, data }))
  }).listen(actionPort, '127.0.0.1')
  await once(mock, 'listening')
  const db = new DatabaseSync(process.env.HUMANENGINE_DB, { readOnly: true })
  try {
    const recalled = db.prepare('SELECT 1 FROM recall_tombstones WHERE scene_id=? AND message_id=?')
    assert.ok(!recalled.get(scene, source))
    await enable(true)
    assert.ok(login)
    const connected = candidatePackage ? await connectedPackage(candidatePackage) : undefined
    const body = JSON.stringify({
      post_type: 'notice', notice_type: 'group_recall', self_id: 42, group_id: 900,
      user_id: 7, operator_id: 7, message_id: 101, time: Math.floor(Date.now() / 1000),
    })
    const signature = createHmac('sha1', eventToken).update(body).digest('hex')
    const response = await fetch('http://127.0.0.1:' + eventPort + '/onebot/events', {
      method: 'POST', body, signal: AbortSignal.timeout(5000),
      headers: { 'Content-Type': 'application/json', 'X-Self-ID': '42', 'X-Signature': 'sha1=' + signature },
    })
    assert.equal(response.status, 204)
    const deadline = Date.now() + 10000
    while (!recalled.get(scene, source) && Date.now() < deadline) await delay(50)
    assert.ok(recalled.get(scene, source))
    if (candidatePackage) {
      // Check while the same adapter is still live, before disable or restart.
      for (const [person, expected] of [['linked', b], ['valid', d]]) {
        const profile = await read('memory-people/profile?sceneId=' + encodeURIComponent(scene) + '&personId=' + person)
        assert.deepEqual(profile.records.map(row => row.id), [expected])
      }
    }
    await enable(false)
    console.log(JSON.stringify({ login, admitted: response.status, tombstone: true, connected }))
  } finally {
    db.close()
    mock.close()
    mock.closeAllConnections()
  }
}
run().catch(err => { console.error(err.name, err.message); process.exitCode = 1 })
