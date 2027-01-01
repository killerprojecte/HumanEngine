import { mkdirSync, readFileSync, writeFileSync } from 'node:fs'

const OPENAPI_PATH = 'openapi.json'
const EMBEDDED_OPENAPI_PATH = 'backend/compatibility/openapi.json'
const TYPES_PATH = 'app/types/api.d.ts'

interface OpenAPIDocument {
  openapi?: string
  paths?: Record<string, Record<string, unknown>>
  components?: {
    schemas?: Record<string, unknown>
  }
}

function collectSchemaRefs(node: unknown, refs: Set<string>): void {
  if (!node || typeof node !== 'object') return
  if (Array.isArray(node)) {
    for (const item of node) collectSchemaRefs(item, refs)
    return
  }
  const obj = node as Record<string, unknown>
  if (typeof obj.$ref === 'string' && obj.$ref.startsWith('#/components/schemas/')) {
    refs.add(obj.$ref.slice('#/components/schemas/'.length))
  }
  for (const val of Object.values(obj)) {
    collectSchemaRefs(val, refs)
  }
}

function verifyContractParity(rawSpec: string, spec: OpenAPIDocument, dts: string): void {
  if (spec.openapi !== '3.1.0') {
    throw new Error(`Expected OpenAPI 3.1.0 in ${OPENAPI_PATH}, got ${String(spec.openapi)}`)
  }
  const embeddedRaw = readFileSync(EMBEDDED_OPENAPI_PATH, 'utf8')
  if (embeddedRaw !== rawSpec) {
    throw new Error(
      `Contract drift detected: ${EMBEDDED_OPENAPI_PATH} differs from ${OPENAPI_PATH}. Run "npm run contract" to sync.`,
    )
  }
  const schemas = spec.components?.schemas ?? {}
  const refs = new Set<string>()
  collectSchemaRefs(spec, refs)
  for (const refName of refs) {
    if (!(refName in schemas)) {
      throw new Error(`Unresolved OpenAPI schema $ref: #/components/schemas/${refName}`)
    }
  }
  for (const schemaName of Object.keys(schemas)) {
    if (!dts.includes(`${schemaName}:`)) {
      throw new Error(`Missing schema type "${schemaName}" in ${TYPES_PATH}`)
    }
  }
  const httpMethods = ['get', 'put', 'post', 'delete', 'patch']
  for (const [routePath, methods] of Object.entries(spec.paths ?? {})) {
    const marker = `"${routePath}":`
    const idx = dts.indexOf(marker)
    if (idx === -1) {
      throw new Error(`Missing route "${routePath}" in ${TYPES_PATH}`)
    }
    const nextRouteIdx = dts.indexOf('\n    "/api/', idx + marker.length)
    const slice = dts.slice(idx, nextRouteIdx === -1 ? undefined : nextRouteIdx)
    for (const method of httpMethods) {
      if (method in methods && !slice.includes(`        ${method}: {`)) {
        throw new Error(`Missing method "${method.toUpperCase()} ${routePath}" in ${TYPES_PATH}`)
      }
    }
  }
}

const rawSpec = readFileSync(OPENAPI_PATH, 'utf8')
const spec = JSON.parse(rawSpec) as OpenAPIDocument

if (process.argv.includes('--check')) {
  const currentTypes = readFileSync(TYPES_PATH, 'utf8')
  verifyContractParity(rawSpec, spec, currentTypes)
} else {
  const normalized = JSON.stringify(spec, null, 2) + '\n'
  writeFileSync(OPENAPI_PATH, normalized)
  writeFileSync(EMBEDDED_OPENAPI_PATH, normalized)
  const { default: openapiTS, astToString } = await import('openapi-typescript')
  mkdirSync('app/types', { recursive: true })
  const generated = astToString(await openapiTS(spec as Parameters<typeof openapiTS>[0]))
  writeFileSync(TYPES_PATH, generated)
  verifyContractParity(normalized, spec, generated)
}
