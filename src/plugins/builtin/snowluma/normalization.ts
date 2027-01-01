import { imageParts, facePart } from './image-segments.ts'
import { displayName, qqAvatar } from './profiles.ts'
import {
  OneBotError,
  object,
  rawId,
  rawIdOrUrl,
  encode,
  time,
  type Obj,
  type Message,
  type SceneRef,
} from './protocol.ts'

interface NormalizationContext {
  accountId: string
  scene: (kind: 'group' | 'private', peer: string) => SceneRef
  messageId: (scene: SceneRef, platformId: string) => string
  userId: (platformId: string) => string
  isRecalled: (sceneId: string, messageId: string) => boolean
}

/** Normalize platform messages without network access or cross-scene fallback. */
export function normalizeMessage(
  context: NormalizationContext,
  event: Obj,
  origin: Message['origin'],
  expected?: SceneRef,
): { message: Message; scene: SceneRef } {
  if (event.self_id !== undefined && rawId(event.self_id) !== context.accountId)
    throw new OneBotError('account_mismatch')
  if (!['group', 'private'].includes(String(event.message_type)))
    throw new OneBotError('unsupported_scene_type')
  const kind = event.message_type as 'group' | 'private'
  if (kind === 'private' && event.sub_type === 'group')
    throw new OneBotError('temporary_private_session_unsupported')
  const sender = rawId(event.user_id ?? object(event.sender).user_id)
  const peer =
    kind === 'group'
      ? rawId(event.group_id)
      : sender === context.accountId
        ? rawId(event.target_id)
        : sender
  const scene = context.scene(kind, peer)
  if (expected && scene.id !== expected.id) throw new OneBotError('scene_mismatch')
  const senderInfo =
    event.sender && typeof event.sender === 'object' && !Array.isArray(event.sender)
      ? (event.sender as Obj)
      : {}
  const senderDisplayName = displayName(senderInfo.card) ?? displayName(senderInfo.nickname)
  scene.displayName =
    kind === 'group'
      ? displayName(event.group_name)
      : sender === peer
        ? senderDisplayName
        : undefined
  scene.avatarUrl = qqAvatar(peer, kind === 'group')
  const id = context.messageId(scene, rawId(event.message_id))
  const message: Message = {
    id,
    sceneId: scene.id,
    senderId: context.userId(sender),
    senderPlatformId: sender,
    senderDisplayName,
    senderAvatarUrl: qqAvatar(sender),
    sentAt: time(event.time),
    receivedAt: new Date().toISOString(),
    origin,
    parts: [],
    status: 'available',
  }
  if (context.isRecalled(scene.id, id)) {
    message.status = 'recalled'
    return { message, scene }
  }
  const segments = typeof event.message === 'string' ? parseCqMessage(event.message) : event.message
  if (!Array.isArray(segments)) {
    message.parts = [{ type: 'unsupported', description: 'Configure OneBot array message format' }]
    return { message, scene }
  }
  for (const item of segments) {
    const segment = object(item)
    const data = object(segment.data)
    if (segment.type === 'text' && typeof data.text === 'string')
      message.parts.push({ type: 'text', text: data.text })
    else if (segment.type === 'at')
      message.parts.push({
        type: 'mention',
        userId: data.qq === 'all' ? 'all' : context.userId(rawId(data.qq)),
      })
    else if (segment.type === 'reply') message.replyToId = context.messageId(scene, rawId(data.id))
    else if (['image', 'mface', 'sticker', 'emoji'].includes(String(segment.type)))
      message.parts.push(...imageParts(scene.id, String(segment.type), data))
    else if (segment.type === 'redbag') {
      const recipients = redBagRecipients(data)
      message.parts.push({
        type: 'redbag',
        description:
          (typeof data.title === 'string' && data.title) ||
          (typeof data.notice === 'string' && data.notice) ||
          'QQ red bag',
        ...(recipients !== undefined
          ? {
              recipientIds: recipients.map((id) => context.userId(id)),
              claimable: recipients.includes(context.accountId),
            }
          : {}),
      })
    } else if (segment.type === 'face') message.parts.push(facePart(data))
    else if (['record', 'video'].includes(String(segment.type)))
      message.parts.push({
        type: 'media',
        assetId: `ob:media:${encode({ sceneId: scene.id, type: segment.type, file: rawIdOrUrl(data.url || data.file || data.file_id || (typeof data.base64 === 'string' ? `base64://${data.base64}` : undefined)), ...(typeof (data.file_id ?? data.file) === 'string' ? { fileId: data.file_id ?? data.file } : {}) })}`,
        mediaType: segment.type === 'record' ? 'audio/unknown' : 'video/unknown',
      })
    else
      message.parts.push({
        type: 'unsupported',
        description: `OneBot segment: ${String(segment.type).slice(0, 40)}`,
      })
  }
  return { message, scene }
}

/** CQ decoding happens once, after delimiters are parsed (escaped commas are data). */
export function parseCqMessage(value: string): Obj[] {
  const unescape = (text: string) =>
    text
      .replaceAll('&#91;', '[')
      .replaceAll('&#93;', ']')
      .replaceAll('&#44;', ',')
      .replaceAll('&amp;', '&')
  const result: Obj[] = []
  let cursor = 0
  let windowStart = 0
  while (windowStart < value.length) {
    const end = value.indexOf(']', windowStart)
    if (end < 0) break
    // A CQ code ends at the first literal closing bracket. Search each disjoint
    // window only once, including malformed prefixes; never rescan an open tail.
    const window = value.slice(windowStart, end)
    let start = window.indexOf('[CQ:')
    while (start >= 0) {
      const typeStart = start + 4
      let typeEnd = typeStart
      while (typeEnd < window.length) {
        const code = window.charCodeAt(typeEnd)
        if (
          (code >= 65 && code <= 90) ||
          (code >= 97 && code <= 122) ||
          (code >= 48 && code <= 57) ||
          code === 95
        )
          typeEnd++
        else break
      }
      if (typeEnd > typeStart && (typeEnd === window.length || window[typeEnd] === ',')) {
        const absoluteStart = windowStart + start
        if (absoluteStart > cursor)
          result.push({
            type: 'text',
            data: { text: unescape(value.slice(cursor, absoluteStart)) },
          })
        const data: Obj = {}
        for (const pair of window.slice(typeEnd).split(',').slice(1)) {
          const equal = pair.indexOf('=')
          if (equal > 0) data[pair.slice(0, equal)] = unescape(pair.slice(equal + 1))
        }
        result.push({ type: window.slice(typeStart, typeEnd), data })
        cursor = end + 1
        break
      }
      // A name contains no '[', so no candidate was skipped while reading it.
      start = window.indexOf('[CQ:', typeEnd)
    }
    windowStart = end + 1
  }
  if (cursor < value.length)
    result.push({ type: 'text', data: { text: unescape(value.slice(cursor)) } })
  return result
}

// LumaQwQ sends a list in the segment, or its JSON text through CQ.
function redBagRecipients(data: Obj): string[] | undefined {
  let raw = data.grap_uin ?? data.grapUin
  if (raw === undefined || raw === null)
    return String(data.red_channel ?? data.redChannel) === '1024' &&
      String(data.msg_type ?? data.msgType) === '8'
      ? []
      : undefined
  if (typeof raw === 'string') {
    try {
      raw = JSON.parse(raw)
    } catch {
      return []
    }
  }
  if (!Array.isArray(raw)) return []
  try {
    const ids = raw.map(rawId)
    return ids.every((id) => /^[0-9]+$/.test(id) && id !== '0') ? [...new Set(ids)] : []
  } catch {
    return []
  }
}
