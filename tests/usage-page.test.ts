import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { parse, compileScript, compileTemplate } from '@vue/compiler-sfc'
import { transformSync } from 'esbuild'
import { ref, computed, watch, nextTick, effectScope, createSSRApp } from 'vue'
import { renderToString } from '@vue/server-renderer'

// Executes the real page setup with transport/lifecycle stubs; not rendered browser QA.
const filename = new URL('../app/pages/models.vue', import.meta.url)
const descriptor = parse(readFileSync(filename, 'utf8'), { filename: filename.pathname }).descriptor
const code = transformSync(compileScript(descriptor, { id: 'usage-page-test' }).content, {
  loader: 'ts',
  format: 'cjs',
}).code
const require = createRequire(filename)
type Transport = (...args: any[]) => Promise<any>
function page(get: Transport, post?: Transport) {
  const module = { exports: {} as any }
  const noop = () => undefined
  const mounted: Array<() => void> = []
  const unmounting: Array<() => void> = []
  new Function(
    'require',
    'module',
    'exports',
    'ref',
    'computed',
    'watch',
    'onMounted',
    'onBeforeUnmount',
    'onBeforeRouteLeave',
    'window',
    'useI18n',
    'useApi',
    code,
  )(
    require,
    module,
    module.exports,
    ref,
    computed,
    watch,
    (callback: () => void) => mounted.push(callback),
    (callback: () => void) => unmounting.push(callback),
    noop,
    { addEventListener: noop, removeEventListener: noop },
    () => ({
      t: (key: string, args?: Record<string, unknown>) =>
        key === 'usagePartialCounter'
          ? `${key}[${args?.value};${args?.known}/${args?.total}]`
          : key,
      locale: ref('en'),
    }),
    () => ({ client: { GET: get, POST: post } }),
  )
  const scope = effectScope()
  return {
    state: scope.run(() => module.exports.default.setup({}, { expose: noop })),
    mount: () => mounted.forEach((callback) => callback()),
    close: () => {
      unmounting.forEach((callback) => callback())
      scope.stop()
    },
  }
}
function reply(calls: number, incomplete = false) {
  return {
    data: [
      {
        day: '2026-11-04',
        calls,
        inputTokens: calls * 100,
        outputTokens: 20,
        reportedInputTokens: calls * 100,
        reportedOutputTokens: 20,
        reportedUsageCalls: calls,
        cacheRateInputTokens: calls * 100,
        cacheRateReadTokens: calls * 50,
        cacheRateKnownCalls: calls,
        cacheReadInputTokens: calls * 50,
        cacheWriteInputTokens: 0,
        unknownUsageCalls: 0,
        cacheReadKnownCalls: calls,
        cacheWriteKnownCalls: calls,
        estimatedUsd: 0.1,
        pricedCalls: calls,
        partialPricedCalls: 0,
      },
    ],
    response: new Response(null, { headers: { 'X-Usage-Incomplete': String(incomplete) } }),
  }
}

const settle = () => new Promise<void>((resolve) => setImmediate(resolve))

test('usage queries start only upon entering Usage, not on the initial Models page or a hidden probe', async () => {
  const models = {
    providers: [{ id: 'provider-a' }],
    models: [{ id: 'model-a', providerId: 'provider-a', capabilities: ['text'] }],
    routes: [],
  }
  const requests: string[] = []
  const { state, mount, close } = page(
    async (path: string) => {
      requests.push(path)
      if (path === '/api/models') return { data: models }
      if (path === '/api/model-protocols') return { data: [] }
      return reply(1)
    },
    async (path: string) => {
      requests.push(path)
      return { data: {} }
    },
  )
  try {
    mount()
    await settle()
    assert.equal(state.section.value, 'models')
    assert.deepEqual(requests, ['/api/models', '/api/model-protocols'])
    state.beginEdit('model', 'model-a')
    state.pendingProbe.value = true
    await state.runProbe()
    assert.deepEqual(requests.slice(2), ['/api/models', '/api/models/{id}/probe'])
    state.section.value = 'usage'
    await settle()
    assert.deepEqual(requests.slice(4), ['/api/usage', '/api/usage'])
    assert.equal(state.usage.value[0].calls, 1)
  } finally {
    close()
  }
})

test('leaving Usage and unmounting cancel both reads without an error', async () => {
  const signals: AbortSignal[] = []
  const { state, close } = page(async (_path, { signal }: { signal: AbortSignal }) => {
    signals.push(signal)
    return new Promise((_resolve, reject) => {
      signal.addEventListener('abort', () => reject(signal.reason), { once: true })
    })
  })
  try {
    state.section.value = 'usage'
    await nextTick()
    assert.equal(state.usageBusy.value, true)
    assert.equal(signals.length, 2)
    state.section.value = 'models'
    await settle()
    assert.ok(signals.every((signal) => signal.aborted))
    assert.equal(state.usageBusy.value, false)
    assert.equal(state.usageRangeError.value, '')
    state.section.value = 'usage'
    await nextTick()
    assert.equal(signals.length, 4)
    assert.ok(signals.slice(2).every((signal) => !signal.aborted))
  } finally {
    close()
  }
  await settle()
  assert.ok(signals.every((signal) => signal.aborted))
  assert.equal(state.usageRangeError.value, '')
})

test('range switching ignores out-of-order results and keeps totals/timeline on the latest response', async () => {
  const pending: Array<(value: any) => void> = []
  const queries: any[] = []
  const signals: AbortSignal[] = []
  const { state, close } = page(async (_path, options) => {
    queries.push(options.params.query)
    signals.push(options.signal)
    return new Promise((resolve) => pending.push(resolve))
  })
  try {
    state.section.value = 'usage'
    await nextTick()
    state.usagePreset.value = '7d'
    await nextTick()
    assert.equal(pending.length, 4)
    assert.equal(signals[0], signals[1])
    assert.equal(signals[0]!.aborted, true)
    assert.equal(signals[2], signals[3])
    assert.equal(signals[2]!.aborted, false)
    assert.equal(queries[1].bucket, 'hour')
    assert.equal(queries[3].bucket, 'day')
    pending[2]!(reply(7))
    pending[3]!(reply(7))
    await new Promise((resolve) => setImmediate(resolve))
    assert.equal(state.usage.value[0].calls, 7)
    assert.equal(state.usageBusy.value, false)
    pending[0]!(reply(24, true))
    pending[1]!(reply(24, true))
    await settle()
    assert.equal(state.usage.value[0].calls, 7)
    assert.equal(state.timeline.value[0].calls, 7)
    assert.equal(state.usageIncomplete.value, false)
  } finally {
    close()
  }
})

test('custom ranges validate before fetching and propagate incomplete/unknown accounting', async () => {
  let calls = 0
  const { state, close } = page(async () => {
    calls++
    return reply(2, true)
  })
  try {
    state.usagePreset.value = 'custom'
    await nextTick()
    await state.loadUsage()
    assert.equal(calls, 0)
    assert.equal(state.usageRangeError.value, 'usageInvalidRange')
    state.customStart.value = '2026-11-03T00:00'
    state.customEnd.value = '2026-11-04T00:00'
    await state.loadUsage()
    assert.equal(calls, 2)
    assert.equal(state.usageIncomplete.value, true)
    assert.equal(state.timelineIncomplete.value, true)
    assert.equal(
      state.cacheRate({ rateInput: 200, rateRead: 100, calls: 2, rateKnown: 2 }),
      '50.0%',
    )
    assert.equal(
      state.cacheRate({ rateInput: 200, rateRead: 100, calls: 2, rateKnown: 0 }),
      'usageCounterUnknown',
    )
    assert.equal(
      state.cacheRate({ rateInput: 0, rateRead: 0, calls: 0, rateKnown: 0 }),
      'usageCounterUnknown',
    )
  } finally {
    close()
  }
})

test('each usage result settles independently without cancelling its sibling', async () => {
  let release!: (value: ReturnType<typeof reply>) => void
  let signal!: AbortSignal
  const { state, close } = page(async (_path, options) => {
    signal = options.signal
    if (!options.params.query.bucket) return new Promise((resolve) => (release = resolve))
    throw new Error('timeline transport failure')
  })
  try {
    const loading = state.loadUsage()
    await settle()
    assert.equal(state.timelineStatus.value, 'failed')
    assert.equal(state.summaryStatus.value, 'loading')
    assert.equal(signal.aborted, false)
    release(reply(7, true))
    await loading
    assert.equal(state.usage.value[0].calls, 7)
    assert.equal(state.summaryStatus.value, 'ready')
    assert.equal(state.timelineStatus.value, 'failed')
    assert.equal(state.usageIncomplete.value, true)
    assert.equal(state.timelineIncomplete.value, false)
    assert.ok(state.selectedRange.value)
  } finally {
    close()
  }
})

test('transport failure clears stale rows and loading state', async () => {
  const { state, close } = page(async () => {
    throw new Error('synthetic network failure')
  })
  try {
    state.usage.value = reply(1).data
    await state.loadUsage()
    assert.deepEqual(state.usage.value, [])
    assert.deepEqual(state.timeline.value, [])
    assert.equal(state.usageBusy.value, false)
    assert.equal(state.summaryStatus.value, 'failed')
    assert.equal(state.timelineStatus.value, 'failed')
    assert.equal(state.selectedRange.value, undefined)
  } finally {
    close()
  }
})

test('rendered chart marks unknown counters instead of drawing zero bars, and labels partial subtotals', async () => {
  const template = compileTemplate({
    source: descriptor.template!.content,
    filename: filename.pathname,
    id: 'usage-render-test',
  })
  assert.deepEqual(template.errors, [])
  const output = { exports: {} as any }
  new Function(
    'require',
    'module',
    'exports',
    transformSync(template.code, { loader: 'ts', format: 'cjs' }).code,
  )(require, output, output.exports)
  const { state, close } = page(async () => reply(2))
  try {
    state.section.value = 'usage'
    await settle()
    state.chartMode.value = 'bar'
    const unknown = {
      ...reply(2).data[0],
      inputTokens: 999,
      outputTokens: 999,
      unknownUsageCalls: 2,
      reportedUsageCalls: 0,
      reportedInputTokens: 0,
      reportedOutputTokens: 0,
      cacheReadKnownCalls: 0,
      cacheWriteKnownCalls: 0,
      cacheReadInputTokens: 0,
    }
    state.timeline.value = [unknown]
    const render = async () => {
      const app = createSSRApp({ setup: () => ({ ...state }), render: output.exports.render })
      app.config.warnHandler = () => undefined
      app.component('UModal', { render: () => null })
      return renderToString(app)
    }
    let html = await render()
    assert.doesNotMatch(html, /data-segment=/)
    assert.match(html, /title="[^"]*usageInput: usageCounterUnknown/)
    assert.equal(
      state.timelineMax.value,
      1,
      'unknown token counts must not distort the chart scale',
    )
    assert.equal((html.match(/data-unknown="true"/g) ?? []).length, 1)
    state.timeline.value = [
      {
        ...unknown,
        reportedUsageCalls: 1,
        reportedInputTokens: 100,
        reportedOutputTokens: 20,
        cacheReadKnownCalls: 1,
        cacheReadInputTokens: 50,
      },
    ]
    html = await render()
    assert.match(html, /data-segment="input"/)
    assert.match(html, /data-segment="read" data-partial="true"/)
    assert.doesNotMatch(html, /data-segment="write"/)
    assert.match(html, /title="[^"]*usageCacheRead: usagePartialCounter\[50;1\/2\]/)
    assert.match(html, /aria-label="[^"]*usageInput: usagePartialCounter\[100;1\/2\]/)
    state.timeline.value = [
      {
        ...reply(2).data[0],
        inputTokens: 10000,
        reportedInputTokens: 10000,
        outputTokens: 2000,
        reportedOutputTokens: 2000,
        cacheReadInputTokens: 6000,
        cacheWriteInputTokens: 1000,
      },
    ]
    html = await render()
    assert.equal(state.timelineMax.value, 10000)
    assert.equal((html.match(/data-segment=/g) ?? []).length, 4)
    assert.match(html, /data-segment="input" data-partial="false" style="height:100%;/)
    assert.match(html, /role="img"[^>]*aria-label="[^"]*usageInput: 10000/)
    assert.match(html, /title="10000">10K/)
    state.chartMode.value = 'line'
    html = await render()
    assert.equal((html.match(/data-series=/g) ?? []).length, 4)
    assert.doesNotMatch(html, /data-segment=/)
    assert.match(html, /polyline/)
    state.timeline.value = Array.from({ length: 49 }, (_, i) => ({
      ...reply(2).data[0],
      day: new Date(Date.UTC(2026, 10, 1, i)).toISOString(),
    }))
    html = await render()
    assert.match(html, /min-width:1764px/)
    state.timeline.value = [
      {
        ...reply(2).data[0],
        inputTokens: 10000,
        reportedInputTokens: 10000,
        outputTokens: 2000,
        reportedOutputTokens: 2000,
        cacheReadInputTokens: 6000,
        cacheWriteInputTokens: 1000,
      },
    ]

    state.chartMode.value = 'bar'
    html = await render()
    assert.equal((html.match(/data-segment=/g) ?? []).length, 4)
  } finally {
    close()
  }
})

test('Planner cache metrics stay role-scoped and token-weighted while costs and token charts include every role', () => {
  const { state, close } = page(async () => reply(1))
  const base = reply(1).data[0]!
  const plannerA = {
    ...base,
    role: 'planner',
    modelId: 'shared-model',
    providerId: 'provider-a',
    apiModelName: 'api-model',
    day: '2026-11-04T08:00:00Z',
    inputTokens: 100,
    reportedInputTokens: 100,
    cacheRateInputTokens: 100,
    cacheRateReadTokens: 90,
    cacheReadInputTokens: 90,
    estimatedUsd: 1,
  }
  const plannerB = {
    ...plannerA,
    providerId: 'provider-b',
    inputTokens: 900,
    reportedInputTokens: 900,
    cacheRateInputTokens: 900,
    cacheReadInputTokens: 90,
    estimatedUsd: 2,
  }
  const replyer = {
    ...plannerA,
    role: 'replyer',
    inputTokens: 10000,
    reportedInputTokens: 10000,
    cacheReadInputTokens: 0,
    estimatedUsd: 3,
  }
  const vision = {
    ...replyer,
    role: 'vision',
    day: '2026-11-04T09:00:00Z',
    inputTokens: 20000,
    reportedInputTokens: 20000,
    estimatedUsd: 4,
  }
  const setRows = (rows: (typeof plannerA)[]) => {
    state.usage.value = rows
    state.timeline.value = rows
  }
  try {
    setRows([plannerA, plannerB, replyer, vision])
    assert.equal(state.usageTotals.value.usd, 10)
    assert.equal(state.usageTotals.value.input, 31000)
    assert.equal(state.usageTotals.value.calls, 4)
    assert.equal(state.plannerTotals.value.input, 1000)
    assert.equal(state.plannerTotals.value.read, 180)
    assert.equal(state.plannerTotals.value.calls, 2)
    assert.equal(state.plannerCacheRate(state.plannerTotals.value), '18.0%')
    assert.equal(state.plannerGroups.value.length, 2)
    assert.deepEqual(
      state.plannerGroups.value.map((group: any) => [
        group.providerId,
        state.plannerCacheRate(group),
      ]),
      [
        ['provider-a', '90.0%'],
        ['provider-b', '10.0%'],
      ],
    )
    const [first, second] = state.timelineRows.value
    assert.equal(first.input, 11000)
    assert.equal(state.plannerCacheRate(first.planner), '18.0%')
    assert.match(state.timelineTooltip(first), /usagePlannerCacheRate: 18\.0%/)
    assert.equal(second.input, 20000)
    assert.equal(state.plannerCacheRate(second.planner), 'usagePlannerNoCalls')
    assert.match(state.timelineTooltip(second), /usagePlannerCacheRate: usagePlannerNoCalls/)
    assert.equal(state.plannerCacheRate(state.plannerTotals.value, true), 'usageReportedRate')

    setRows([
      plannerA,
      {
        ...plannerB,
        cacheReadKnownCalls: 0,
        cacheReadInputTokens: 0,
        cacheRateKnownCalls: 0,
        cacheRateInputTokens: 0,
        cacheRateReadTokens: 0,
      },
      replyer,
    ])
    assert.equal(state.plannerCacheRate(state.plannerTotals.value), 'usageReportedRate')
    assert.equal(state.plannerCacheRate(state.timelineRows.value[0].planner), 'usageReportedRate')
    assert.equal(state.plannerTotals.value.rateInput, 100)
    assert.equal(state.plannerTotals.value.rateRead, 90)
    setRows([
      {
        ...plannerA,
        unknownUsageCalls: 1,
        cacheRateKnownCalls: 0,
        cacheRateInputTokens: 0,
        cacheRateReadTokens: 0,
      },
    ])
    assert.equal(state.plannerCacheRate(state.plannerTotals.value), 'usageCounterUnknown')
    setRows([replyer, vision])
    assert.equal(state.usageTotals.value.usd, 7)
    assert.equal(state.plannerCacheRate(state.plannerTotals.value), 'usagePlannerNoCalls')
    assert.deepEqual(state.plannerGroups.value, [])
    setRows([{ ...plannerA, cacheReadInputTokens: 0, cacheRateReadTokens: 0 }])
    assert.equal(
      state.plannerCacheRate(state.plannerTotals.value),
      '0.0%',
      'explicit known zero remains distinct from missing data',
    )
  } finally {
    close()
  }
})

test('Planner coverage headers do not inherit unrelated historical gaps and chart requests carry browser timezone', async () => {
  const queries: any[] = []
  const { state, close } = page(async (_path, options) => {
    queries.push(options.params.query)
    const result = reply(1, true)
    result.response.headers.set('X-Usage-Planner-Incomplete', 'false')
    return result
  })
  try {
    await state.loadUsage()
    assert.equal(state.usageIncomplete.value, true)
    assert.equal(state.timelineIncomplete.value, true)
    assert.equal(state.plannerUsageIncomplete.value, false)
    assert.equal(state.plannerTimelineIncomplete.value, false)
    assert.equal(queries[1].timeZone, Intl.DateTimeFormat().resolvedOptions().timeZone)
    assert.equal(queries[0].timeZone, undefined, 'summary preserves original historical-day totals')
  } finally {
    close()
  }
})

test('mixed usage retains reported all-role subtotals and paired Planner denominators', () => {
  const { state, close } = page(async () => reply(1))
  try {
    const mixed = {
      ...reply(4).data[0],
      role: 'planner',
      inputTokens: 9999,
      outputTokens: 8888,
      unknownUsageCalls: 2,
      reportedInputTokens: 800,
      reportedOutputTokens: 60,
      reportedUsageCalls: 2,
      cacheReadInputTokens: 700,
      cacheReadKnownCalls: 3,
      cacheRateInputTokens: 500,
      cacheRateReadTokens: 200,
      cacheRateKnownCalls: 1,
    }
    state.usage.value = [mixed]
    state.timeline.value = [mixed]
    assert.equal(state.usageTotals.value.input, 800)
    assert.equal(state.usageTotals.value.output, 60)
    assert.equal(state.usageTotals.value.reported, 2)
    assert.equal(state.timelineRows.value[0].input, 800)
    assert.equal(state.cacheRate(state.plannerTotals.value), '40.0%')
    assert.equal(state.plannerCacheRate(state.plannerTotals.value), 'usageReportedRate')
    assert.equal(state.plannerTotals.value.rateKnown, 1)
    assert.equal(state.timelineMax.value, 800)
    const input = state.chartLines.value.find((line: any) => line.key === 'input')
    assert.equal(input.segments[0][0].partial, true)
    state.usage.value = [
      {
        ...mixed,
        reportedUsageCalls: 0,
        reportedInputTokens: 0,
        reportedOutputTokens: 0,
        cacheRateKnownCalls: 0,
        cacheRateInputTokens: 0,
        cacheRateReadTokens: 0,
      },
    ]
    assert.equal(state.plannerCacheRate(state.plannerTotals.value), 'usageCounterUnknown')
    assert.equal(state.counter(0, 0, 4), 'usageCounterUnknown')
    assert.equal(state.counter(0, 4, 4), '0')
  } finally {
    close()
  }
})
