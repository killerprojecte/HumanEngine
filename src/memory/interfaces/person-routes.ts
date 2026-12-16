import { OpenAPIHono, createRoute, z } from '@hono/zod-openapi'
import type { MemoryService } from '../../memory.ts'
import type { Store } from '../../store.ts'
import { ErrorSchema } from '../../schema.ts'
import { displayName } from '../../plugins/builtin/snowluma/profiles.ts'
import { listMemorySnapshot } from '../recovery/ledger.ts'
import type { MemoryRecord } from '../domain/contracts.ts'

const json = <T extends z.ZodType>(schema: T, description = 'Success') => ({
  description,
  content: { 'application/json': { schema } },
})
const identifier = z.string().min(1).max(2048)
const query = z.object({ sceneId: identifier }).strict()
const positiveDecimal = (max: number) =>
  z
    .string()
    .regex(/^[1-9][0-9]*$/)
    .refine((text) => Number(text) <= max)
const person = z
  .object({
    personId: identifier,
    displayName: z.string().optional(),
    recordCount: z.number().int().nonnegative(),
  })
  .openapi('MemoryPerson')
const source = z.object({ sceneId: z.string(), messageId: z.string(), senderId: z.string() })
const subjectEvidence = z.object({
  observedAt: z.string().optional(),
  coverage: z.enum(['complete', 'limited']),
  witnesses: z
    .array(
      z.object({
        kind: z.enum(['self', 'mentioned', 'legacy_sender', 'unresolved']),
        personId: z.string().optional(),
        subjectDisplayName: z.string().optional(),
        sourceMessageId: z.string().optional(),
        mentionPartIndex: z.number().int().nonnegative().optional(),
        sources: z.array(source.extend({ senderDisplayName: z.string().optional() })),
        observations: z.array(
          source.extend({ sentAt: z.string().optional(), receivedAt: z.string().optional() }),
        ),
      }),
    )
    .max(40),
})
const status = z.enum(['active', 'disputed', 'superseded', 'invalidated'])
const origin = z.enum(['manual', 'learned'])
const record = z
  .object({
    id: z.string(),
    scope: z.object({ kind: z.literal('scene'), sceneId: z.string(), personId: z.string() }),
    kind: z.enum(['fact', 'claim', 'term', 'experience', 'summary']),
    content: z.string(),
    sources: z.array(source),
    importance: z.enum(['low', 'medium', 'high']),
    confidence: z.number(),
    learnedAt: z.string(),
    observedAt: z.string().optional(),
    subjectEvidence: subjectEvidence.optional(),
    validFrom: z.string().optional(),
    epistemicKind: z
      .enum(['explicit', 'reported', 'observed', 'inferred', 'hypothesis'])
      .optional(),
    occurredAt: z.string().optional(),
    validUntil: z.string().optional(),
    status,
    origin,
    locked: z.boolean(),
    supersedesId: z.string().optional(),
    lineageStatus: z.enum(['verified', 'unverified', 'quarantined']).optional(),
  })
  .openapi('PersonMemoryRecord')
const profile = z
  .object({
    sceneId: identifier,
    personId: identifier,
    displayName: z.string().optional(),
    records: z.array(record),
    total: z.number().int().nonnegative().optional(),
    page: z.number().int().positive().optional(),
    limit: z.number().int().min(1).max(100).optional(),
    subjectEvidenceCoverage: z.enum(['complete', 'limited']),
    timeline: z.array(
      z.object({
        memoryId: z.string(),
        recordedAt: z.string(),
        observedAt: z.string().optional(),
        validFrom: z.string().optional(),
        occurredAt: z.string().optional(),
        validUntil: z.string().optional(),
        status,
        origin,
        sourceCount: z.number().int().nonnegative(),
      }),
    ),
  })
  .openapi('PersonMemoryProfile')
const errors = {
  400: json(ErrorSchema, 'Invalid request'),
  401: json(ErrorSchema, 'Authentication required'),
  404: json(ErrorSchema, 'Scene unavailable'),
}

function personName(store: Store, sceneId: string, personId: string) {
  return displayName(
    store.get<{ senderDisplayName?: string }>(`identity:${sceneId}:${personId}`, {})
      .senderDisplayName,
  )
}

// Use the same current record authorization as a scoped directory, not
// mere presence of a person in the administrative (including inactive) set.
export function pagePersonLabels(store: Store, records: MemoryRecord[], items: MemoryRecord[]) {
  const groups = new Map<string, { wanted: Set<string>; ids: string[] }>()
  for (const { scope } of items) {
    if (scope.kind !== 'scene' || !scope.sceneId || !scope.personId) continue
    if (!groups.has(scope.sceneId)) groups.set(scope.sceneId, { wanted: new Set(), ids: [] })
    groups.get(scope.sceneId)!.wanted.add(scope.personId)
  }
  const labels: { sceneId: string; personId: string; displayName: string }[] = []
  if (!groups.size) return labels
  for (const { scope, id } of records) {
    if (scope.kind !== 'scene' || !scope.personId) continue
    const group = groups.get(scope.sceneId)
    if (group?.wanted.has(scope.personId)) group.ids.push(id)
  }
  for (const [sceneId, { ids, wanted }] of groups) {
    const scene = store.scene(sceneId)
    if (!scene || !['group', 'private'].includes(scene.kind)) continue
    for (const { scope } of listMemorySnapshot(store, { sceneId, simulation: false, ids })) {
      if (
        scope.kind !== 'scene' ||
        scope.sceneId !== sceneId ||
        !scope.personId ||
        !wanted.delete(scope.personId)
      )
        continue
      try {
        const name = personName(store, sceneId, scope.personId)
        if (name) labels.push({ sceneId, personId: scope.personId, displayName: name })
      } catch {
        // A corrupt presentation hint cannot hide an administration row.
      }
    }
  }
  return labels
}

/** Install only on the authenticated administration application, after /api/* middleware. */
export function installPersonMemoryRoutes(
  app: OpenAPIHono,
  { memory, store }: { memory: MemoryService; store: Store },
) {
  const name = (sceneId: string, personId: string) => personName(store, sceneId, personId)
  app.openapi(
    createRoute({
      method: 'get',
      path: '/api/memory-people',
      request: { query },
      responses: {
        200: json(z.object({ sceneId: identifier, people: z.array(person) })),
        ...errors,
      },
    }),
    (c) => {
      const { sceneId } = c.req.valid('query')
      const scene = store.scene(sceneId)
      if (!scene || !['group', 'private'].includes(scene.kind))
        return c.json({ error: 'Scene unavailable' }, 404)
      const people = memory.people({ sceneId, simulation: false }).map((item) => ({
        ...item,
        ...(name(sceneId, item.personId) ? { displayName: name(sceneId, item.personId) } : {}),
      }))
      return c.json({ sceneId, people }, 200)
    },
  )
  app.openapi(
    createRoute({
      method: 'get',
      path: '/api/memory-people/profile',
      request: {
        query: query
          .extend({
            personId: identifier,
            page: positiveDecimal(Number.MAX_SAFE_INTEGER)
              .optional()
              .describe(
                'Return a page of records and their timeline; defaults to page 1 if limit is present.',
              ),
            limit: positiveDecimal(100)
              .optional()
              .describe(
                'Page size, 1–100. Defaults to 20 with page, or all records when both parameters are omitted.',
              ),
          })
          .strict(),
      },
      responses: { 200: json(profile), ...errors },
    }),
    (c) => {
      const { sceneId, personId, page, limit } = c.req.valid('query')
      const scene = store.scene(sceneId)
      if (!scene || !['group', 'private'].includes(scene.kind))
        return c.json({ error: 'Scene unavailable' }, 404)
      const value = memory.personProfile({ sceneId, simulation: false }, personId)
      const evidenceBatch = memory.subjectEvidenceBatch(
        { sceneId, simulation: false },
        value.records.map((record) => record.id),
      )
      // Parsing keeps the HTTP view limited to this contract, even if domain records grow.
      const snapshot = profile.parse({
        ...value,
        subjectEvidenceCoverage: evidenceBatch.coverage,
        records: value.records.map((record) => {
          const evidence = evidenceBatch.items.get(record.id)
          return {
            ...record,
            subjectEvidence: evidence
              ? {
                  ...evidence,
                  witnesses: evidence.witnesses.map((witness) => ({
                    ...witness,
                    subjectDisplayName: witness.personId
                      ? name(sceneId, witness.personId)
                      : undefined,
                    sources: witness.sources.map((source) => ({
                      ...source,
                      senderDisplayName:
                        source.sceneId === sceneId ? name(sceneId, source.senderId) : undefined,
                    })),
                  })),
                }
              : undefined,
          }
        }),
        displayName: value.records.length ? name(sceneId, personId) : undefined,
      })
      if (page === undefined && limit === undefined) return c.json(snapshot, 200)
      const total = snapshot.records.length
      const size = Number(limit ?? 20)
      const current = Math.min(Number(page ?? 1), Math.max(1, Math.ceil(total / size)))
      const start = (current - 1) * size
      const records = snapshot.records.slice(start, start + size)
      const ids = new Set(records.map((item) => item.id))
      return c.json(
        {
          ...snapshot,
          records,
          timeline: snapshot.timeline.filter((item) => ids.has(item.memoryId)),
          total,
          page: current,
          limit: size,
        },
        200,
      )
    },
  )
}
