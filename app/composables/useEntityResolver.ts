import type { components } from '~/types/api'
import { humanName } from '~/utils/chatIdentity'

type ResolvedScene = components['schemas']['ResolvedSceneSummary']
type ResolvedPerson = components['schemas']['ResolvedPersonSummary']
type ResolvedMessage = components['schemas']['MessageRelationRow']

export function shortEntityId(raw: string | undefined | null, head = 8, tail = 4): string {
  if (!raw) return ''
  const trimmed = raw.trim()
  if (trimmed.length <= head + tail + 3) return trimmed
  return `${trimmed.slice(0, head)}…${trimmed.slice(-tail)}`
}

export function useEntityResolver() {
  const { client, authenticated } = useApi()
  const scenes = useState<Record<string, ResolvedScene>>('heEntityScenes', () => ({}))
  const people = useState<Record<string, ResolvedPerson>>('heEntityPeople', () => ({}))
  const messages = useState<Record<string, ResolvedMessage>>('heEntityMessages', () => ({}))
  const triedScenes = useState<Record<string, boolean>>('heEntityTriedScenes', () => ({}))
  const triedPeople = useState<Record<string, boolean>>('heEntityTriedPeople', () => ({}))
  const triedMessages = useState<Record<string, boolean>>('heEntityTriedMessages', () => ({}))

  const pendingScenes = new Set<string>()
  const pendingPeople = new Map<string, { sceneId: string; personId: string }>()
  const pendingMessages = new Map<string, { sceneId: string; messageId: string }>()
  let timer: ReturnType<typeof setTimeout> | undefined

  function scheduleFlush() {
    if (timer !== undefined || !import.meta.client || !authenticated.value) return
    timer = setTimeout(() => {
      timer = undefined
      void flush()
    }, 30)
  }

  async function flush() {
    if (!authenticated.value) return
    const sceneIds = [...pendingScenes].slice(0, 64)
    const peopleList = [...pendingPeople.values()].slice(0, 128)
    const messageList = [...pendingMessages.values()].slice(0, 128)
    for (const id of sceneIds) {
      pendingScenes.delete(id)
      triedScenes.value[id] = true
    }
    for (const p of peopleList) {
      const k = `${p.sceneId}|${p.personId}`
      pendingPeople.delete(k)
      triedPeople.value[k] = true
    }
    for (const m of messageList) {
      const k = `${m.sceneId}|${m.messageId}`
      pendingMessages.delete(k)
      triedMessages.value[k] = true
    }
    if (!sceneIds.length && !peopleList.length && !messageList.length) return
    try {
      const { data } = await client.POST('/api/entities/resolve', {
        body: {
          ...(sceneIds.length ? { sceneIds } : {}),
          ...(peopleList.length ? { people: peopleList } : {}),
          ...(messageList.length ? { messages: messageList } : {}),
        },
      })
      if (!data) return
      if (data.scenes) Object.assign(scenes.value, data.scenes)
      if (data.people) Object.assign(people.value, data.people)
      if (data.messages) Object.assign(messages.value, data.messages)
    } catch {
      // Best-effort resolution; UI falls back gracefully to shortEntityId.
    }
    if (pendingScenes.size || pendingPeople.size || pendingMessages.size) {
      scheduleFlush()
    }
  }

  function ensureScenes(ids: Array<string | undefined | null>) {
    let added = false
    for (const raw of ids) {
      const id = raw?.trim()
      if (!id || id.startsWith('sim') || scenes.value[id] || triedScenes.value[id]) continue
      pendingScenes.add(id)
      added = true
    }
    if (added) scheduleFlush()
  }

  function ensurePeople(items: Array<{ sceneId?: string | null; personId?: string | null }>) {
    let added = false
    for (const item of items) {
      const sid = item.sceneId?.trim()
      const pid = item.personId?.trim()
      if (!sid || !pid || pid === 'bot' || pid === 'simulation-user') continue
      const key = `${sid}|${pid}`
      if (people.value[key] || triedPeople.value[key]) continue
      pendingPeople.set(key, { sceneId: sid, personId: pid })
      added = true
    }
    if (added) scheduleFlush()
  }

  function ensureMessages(items: Array<{ sceneId?: string | null; messageId?: string | null }>) {
    let added = false
    for (const item of items) {
      const sid = item.sceneId?.trim()
      const mid = item.messageId?.trim()
      if (!sid || !mid) continue
      const key = `${sid}|${mid}`
      if (messages.value[key] || triedMessages.value[key]) continue
      pendingMessages.set(key, { sceneId: sid, messageId: mid })
      added = true
    }
    if (added) scheduleFlush()
  }

  function sceneSummary(sceneId?: string | null): ResolvedScene | undefined {
    const id = sceneId?.trim()
    if (!id) return undefined
    if (!scenes.value[id] && !triedScenes.value[id]) ensureScenes([id])
    return scenes.value[id]
  }

  function sceneLabel(sceneId?: string | null): string {
    const id = sceneId?.trim()
    if (!id) return ''
    const summary = sceneSummary(id)
    return humanName(summary?.name) || summary?.platformSceneId || shortEntityId(id, 10, 4)
  }

  function personSummary(sceneId?: string | null, personId?: string | null): ResolvedPerson | undefined {
    const sid = sceneId?.trim()
    const pid = personId?.trim()
    if (!sid || !pid) return undefined
    const key = `${sid}|${pid}`
    if (!people.value[key] && !triedPeople.value[key]) ensurePeople([{ sceneId: sid, personId: pid }])
    return people.value[key]
  }

  function personLabel(sceneId?: string | null, personId?: string | null, botText = 'Bot'): string {
    const pid = personId?.trim()
    if (!pid) return ''
    if (pid === 'bot') return botText
    const summary = personSummary(sceneId, pid)
    return humanName(summary?.displayName) || summary?.platformUserId || shortEntityId(pid, 8, 4)
  }

  function messageSummary(sceneId?: string | null, messageId?: string | null): ResolvedMessage | undefined {
    const sid = sceneId?.trim()
    const mid = messageId?.trim()
    if (!sid || !mid) return undefined
    const key = `${sid}|${mid}`
    if (!messages.value[key] && !triedMessages.value[key]) {
      ensureMessages([{ sceneId: sid, messageId: mid }])
    }
    return messages.value[key]
  }

  return {
    scenes,
    people,
    messages,
    ensureScenes,
    ensurePeople,
    ensureMessages,
    sceneSummary,
    sceneLabel,
    personSummary,
    personLabel,
    messageSummary,
    shortEntityId,
  }
}
