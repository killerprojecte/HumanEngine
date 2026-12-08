import { mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import openapiTS, { astToString } from 'openapi-typescript'
import { createRoute, z } from '@hono/zod-openapi'
import { ErrorSchema } from '../src/schema.ts'
import { createApp } from '../src/api.ts'
import { Store } from '../src/store.ts'
const store = new Store(':memory:')
try {
  const app = createApp(store, { token: 'contract-only' })
  // This route is native Go only; the legacy TS runtime does not own its store.
  const replyTrace = z.object({
    sceneId: z.string(),
    turnId: z.string(),
    status: z.string(),
    reason: z.string(),
    action: z.string().optional(),
    counts: z.record(z.string(), z.number().int()).optional(),
    failureCode: z.string().optional(),
    deliveryTool: z.string().optional(),
    targetMessageIds: z.array(z.string()).optional(),
    contextMessageIds: z.array(z.string()).optional(),
    participation: z.object({ action: z.string(), reasonCode: z.string() }).optional(),
    plan: z
      .object({
        strategy: z.string(),
        constraints: z.array(z.string()).optional(),
        facts: z.array(z.object({ text: z.string(), evidenceIds: z.array(z.string()) })).optional(),
        expressionGoals: z.array(z.string()).optional(),
      })
      .optional(),
    steps: z
      .array(
        z.object({
          stage: z.string(),
          status: z.string(),
          durationMs: z.number().int().min(0),
          modelId: z.string().optional(),
          tools: z.array(z.string()).optional(),
          reason: z.string().optional(),
          results: z.number().int().optional(),
        }),
      )
      .nullable(),
    deliveries: z.array(z.object({ messageId: z.string(), sentAtMs: z.number().int() })),
  })
  const replyTraceError = (description: string) => ({
    description,
    content: { 'application/json': { schema: ErrorSchema } },
  })
  app.openapi(
    createRoute({
      method: 'get',
      path: '/api/reply-trace',
      request: {
        query: z.strictObject({ sceneId: z.string().min(1), messageId: z.string().min(1) }),
      },
      responses: {
        200: {
          description:
            'Structured model decisions and delivery for a confirmed reply within the last 24 hours',
          content: { 'application/json': { schema: replyTrace } },
        },
        400: replyTraceError('Invalid request'),
        401: replyTraceError('Authentication required'),
        404: replyTraceError('No retained trace for this scene and message'),
        503: replyTraceError('Service unavailable'),
      },
    }),
    (c) => c.json({ error: 'Native Go only' }, 503),
  )
  const spec = app.getOpenAPI31Document({
    openapi: '3.1.0',
    info: { title: 'HumanEngine API', version: '0.1.0' },
    security: [{ adminToken: [] }],
  })
  // The native Go scene reader also accepts an opaque paging cursor.
  spec.paths?.['/api/scenes/{id}/history']?.get?.parameters?.push({
    name: 'cursor',
    in: 'query',
    required: false,
    description: 'Use the previous page’s nextCursor with the same scene and source.',
    schema: { type: 'string', minLength: 1 },
  })
  const files = {
    'openapi.json': JSON.stringify(spec, null, 2) + '\n',
    'app/types/api.d.ts': astToString(await openapiTS(spec as Parameters<typeof openapiTS>[0])),
  }
  mkdirSync('app/types', { recursive: true })
  for (const [path, content] of Object.entries(files)) {
    if (process.argv.includes('--check')) {
      if (readFileSync(path, 'utf8') !== content)
        throw new Error(`Generated contract differs: ${path}`)
    } else writeFileSync(path, content)
  }
} finally {
  store.close()
}
