import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { transformSync } from 'esbuild'
import * as vue from 'vue'
import { compileScript, parse } from 'vue/compiler-sfc'
import { embeddingIndexActions } from '../app/utils/embedding-index-actions.ts'

const sfc = readFileSync(
  new URL('../app/components/EmbeddingIndexPanel.vue', import.meta.url),
  'utf8',
)
const parsed = parse(sfc)
assert.deepEqual(parsed.errors, [])
const { content } = compileScript(parsed.descriptor, {
  id: 'index-lifecycle',
  genDefaultAs: 'Panel',
})
// Run the actual compiled setup inside Vue's component lifecycle. Only Nuxt
// injection, transport and the renderer are replaced; no DOM is needed here.
const code = transformSync(content + '\nexports.Panel = Panel', {
  loader: 'ts',
  format: 'cjs',
}).code
const render = vue.createRenderer({
  patchProp() {},
  insert() {},
  remove() {},
  createElement: () => ({}),
  createText: () => ({}),
  createComment: () => ({}),
  setText() {},
  setElementText() {},
  parentNode: () => null,
  nextSibling: () => null,
})

function mount(client: {
  GET: (...args: any[]) => Promise<unknown>
  POST?: (...args: any[]) => Promise<unknown>
}) {
  const exports = {} as { Panel: { setup: (...args: any[]) => any; render?: () => null } }
  runInNewContext(code, {
    exports,
    require(name: string) {
      if (name === 'vue') return vue
      if (name === '~/utils/embedding-index-actions') return { embeddingIndexActions }
      throw new Error(name)
    },
    AbortController,
    setInterval,
    clearInterval,
    useI18n: () => ({ t: (key: string) => key }),
    useApi: () => ({ client }),
    ref: vue.ref,
    computed: vue.computed,
    onMounted: vue.onMounted,
    onBeforeUnmount: vue.onBeforeUnmount,
  })
  const component = exports.Panel
  const original = component.setup
  component.render = () => null
  let state:
    | {
        refresh: () => Promise<void>
        request: (action: 'start') => void
        execute: () => Promise<void>
      }
    | undefined
  component.setup = (props, context) => (state = original(props, context))
  const app = render.createApp(component, { configBusy: false })
  app.mount({})
  assert.ok(state)
  let live = true
  return {
    state,
    unmount() {
      if (!live) return
      live = false
      app.unmount()
    },
  }
}

test('unmount cancels an abandoned status GET and drops its queued refresh', async (t) => {
  let reads = 0,
    signal: AbortSignal | undefined
  const view = mount({
    GET: (_path: string, options?: { signal?: AbortSignal }) => {
      reads++
      signal = options?.signal
      return new Promise((_resolve, reject) =>
        signal?.addEventListener('abort', () => reject(signal?.reason), { once: true }),
      )
    },
  })
  t.after(view.unmount)
  assert.equal(reads, 1)
  assert.equal(signal?.aborted, false)
  await view.state.refresh()
  view.unmount()
  await new Promise(setImmediate)
  assert.equal(signal?.aborted, true)
  assert.equal(reads, 1)
})

test('unmount does not abort or repeat an in-flight rebuild POST', async (t) => {
  let posts = 0
  let resolvePost: (result: unknown) => void = () => assert.fail('POST was not dispatched')
  const view = mount({
    GET: async () => ({ data: { state: 'needs_rebuild', selected: { encoderRevision: 'test' } } }),
    POST: (_path: string, options: { signal?: AbortSignal }) => {
      assert.equal(options.signal, undefined)
      posts++
      return new Promise((resolve) => {
        resolvePost = resolve
      })
    },
  })
  t.after(view.unmount)
  await new Promise(setImmediate)
  view.state.request('start')
  const submitted = view.state.execute()
  view.unmount()
  resolvePost({ data: {} })
  await submitted
  assert.equal(posts, 1)
})
