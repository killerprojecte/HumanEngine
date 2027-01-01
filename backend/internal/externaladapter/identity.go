package externaladapter

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/killerprojecte/HumanEngine/backend/internal/dispatch"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsoncompat"
	"github.com/killerprojecte/HumanEngine/backend/internal/profileidentity"
)

// scope is established by the native installer from its descriptor and active
// account. No guest response can name the host's authority namespace.
type scope struct {
	adapter string
	account string
	onebot  bool
	redBags bool
}

type peer struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

func (s scope) scene(p peer) (dispatch.SceneRef, error) {
	if !validWireIdentity(p.ID) || (p.Kind != "group" && p.Kind != "private") {
		return dispatch.SceneRef{}, errors.New("external_adapter_peer_invalid")
	}
	var id string
	if s.onebot {
		id = "ob:s:" + encodeOneBot(s.adapter, s.account, p.Kind, p.ID)
	} else {
		id = "v2:s:" + encode(s.adapter, s.account, p.Kind, p.ID)
	}
	return dispatch.SceneRef{ID: id, Kind: p.Kind, AdapterID: s.adapter, AccountID: s.account, PlatformSceneID: p.ID}, nil
}

func (s scope) sender(id string) string {
	if s.onebot {
		return "ob:u:" + encodeOneBot(s.adapter, s.account, id)
	}
	return "v2:u:" + encode(s.adapter, s.account, id)
}

func messageID(scene dispatch.SceneRef, id string) string {
	if strings.HasPrefix(scene.ID, "ob:s:") {
		raw := jsoncompat.StringArray(id)
		return scene.ID + ":m:" + base64.RawURLEncoding.EncodeToString(raw[1:len(raw)-1])
	}
	return scene.ID + ":m:" + encode(id)
}

func encodeOneBot(values ...string) string {
	return base64.RawURLEncoding.EncodeToString(jsoncompat.StringArray(values...))
}

func platformMessage(scene dispatch.SceneRef, id string) (string, error) {
	prefix := scene.ID + ":m:"
	opaque, ok := strings.CutPrefix(id, prefix)
	if ok {
		raw, err := base64.RawURLEncoding.DecodeString(opaque)
		if strings.HasPrefix(scene.ID, "ob:s:") {
			var value string
			if err == nil && json.Unmarshal(raw, &value) == nil && value != "" && messageID(scene, value) == id {
				return value, nil
			}
			return "", errors.New("external_adapter_reply_scope_mismatch")
		}
		var values [1]string
		if err == nil && json.Unmarshal(raw, &values) == nil && values[0] != "" && encode(values[0]) == opaque {
			return values[0], nil
		}
	}
	return "", errors.New("external_adapter_reply_scope_mismatch")
}

func encode(values ...string) string {
	raw, _ := json.Marshal(values) // Array of strings is always representable.
	return base64.RawURLEncoding.EncodeToString(raw)
}

// event is the versioned guest projection of a signed peer event. The host
// derives message identities and owns origin, source authority and receive time.
// The signed-json and initial OneBot profile provide text; the newer OneBot
// profile carries ordered message parts.
type event struct {
	Type              string
	Peer              peer
	Message           string
	Sender            string
	ReplyTo           string
	SceneDisplayName  *string
	SenderDisplayName *string
	SentAt            time.Time
	Parts             []any
}

func validWireIdentity(value string) bool { return value != "" && utf8.ValidString(value) }

func text(o *jsjson.Object, key string) string {
	raw, _ := o.Get(key)
	value, _ := raw.(string)
	return value
}

func displayName(o *jsjson.Object, key string) *string {
	value, _ := o.Get(key)
	name, present, _ := profileidentity.DisplayName(value)
	if !present {
		return nil
	}
	return &name
}

func fieldObject(o *jsjson.Object, key string) *jsjson.Object {
	raw, _ := o.Get(key)
	value, _ := raw.(*jsjson.Object)
	return value
}

func guestObject(raw []byte) (*jsjson.Object, error) {
	value, err := jsjson.ParseBytes(raw)
	if err != nil {
		return nil, err
	}
	o, ok := value.(*jsjson.Object)
	if !ok {
		return nil, errors.New("external_adapter_guest_object_required")
	}
	return o, nil
}

func (s scope) projectEvent(raw []byte, structured bool) (event, error) {
	o, err := guestObject(raw)
	if err != nil {
		return event{}, err
	}
	return s.projectParsedEvent(o, structured)
}

func (s scope) projectParsedEvent(o *jsjson.Object, structured bool) (event, error) {
	var err error
	p := fieldObject(o, "peer")
	ev := event{Type: text(o, "type"), Message: text(o, "message")}
	switch ev.Type {
	case "message", "recall":
		if p == nil || !validWireIdentity(ev.Message) {
			return event{}, errors.New("external_adapter_event_invalid")
		}
		ev.Peer = peer{Kind: text(p, "kind"), ID: text(p, "id")}
		if ev.Type == "message" {
			ev.Sender, ev.ReplyTo = text(o, "sender"), text(o, "replyTo")
			ev.SentAt, err = time.Parse(time.RFC3339Nano, text(o, "sentAt"))
			if err != nil || !validWireIdentity(ev.Sender) || (ev.ReplyTo != "" && !validWireIdentity(ev.ReplyTo)) {
				return event{}, errors.New("external_adapter_message_invalid")
			}
			if structured {
				ev.SceneDisplayName = displayName(o, "sceneDisplayName")
				ev.SenderDisplayName = displayName(o, "senderDisplayName")
				value, _ := o.Get("parts")
				ev.Parts, err = s.projectParts(value)
				if err != nil {
					return event{}, err
				}
			} else if body := text(o, "text"); body != "" {
				ev.Parts = []any{messagePart("text", jsjson.Member{Key: "text", Value: body})}
			} else {
				return event{}, errors.New("external_adapter_message_invalid")
			}
		}
	case "ignore":
	default:
		return event{}, errors.New("external_adapter_event_invalid")
	}
	return ev, nil
}

func (s scope) message(scene dispatch.SceneRef, in event, now time.Time) (*jsjson.Object, error) {
	return s.messageWithOrigin(scene, in, now, "live")
}

func (s scope) messageWithOrigin(scene dispatch.SceneRef, in event, now time.Time, origin string) (*jsjson.Object, error) {
	const clock = "2006-01-02T15:04:05.000Z"
	out, err := jsjson.NewObject(
		jsjson.Member{Key: "id", Value: messageID(scene, in.Message)},
		jsjson.Member{Key: "sceneId", Value: scene.ID},
		jsjson.Member{Key: "senderId", Value: s.sender(in.Sender)},
		jsjson.Member{Key: "senderPlatformId", Value: in.Sender},
		jsjson.Member{Key: "origin", Value: origin},
		jsjson.Member{Key: "status", Value: "available"},
		jsjson.Member{Key: "sentAt", Value: in.SentAt.UTC().Format(clock)},
		jsjson.Member{Key: "receivedAt", Value: now.UTC().Format(clock)},
		jsjson.Member{Key: "parts", Value: in.Parts},
	)
	if err == nil && in.SenderDisplayName != nil {
		err = out.Set("senderDisplayName", *in.SenderDisplayName)
	}
	if err == nil && in.ReplyTo != "" {
		err = out.Set("replyToId", messageID(scene, in.ReplyTo))
	}
	return out, err
}

// projectParts copies only the supported wire fields into the live row. In
// particular guests cannot manufacture a managed asset or a browser URL.
func (s scope) projectParts(value any) ([]any, error) {
	rows, _ := value.([]any)
	if len(rows) == 0 {
		return nil, errors.New("external_adapter_parts_invalid")
	}
	parts := make([]any, 0, len(rows))
	for _, v := range rows {
		o, _ := v.(*jsjson.Object)
		if o == nil {
			return nil, errors.New("external_adapter_parts_invalid")
		}
		switch text(o, "type") {
		case "text":
			parts = append(parts, messagePart("text", jsjson.Member{Key: "text", Value: text(o, "text")}))
		case "unsupported":
			parts = append(parts, messagePart("unsupported", jsjson.Member{Key: "description", Value: text(o, "description")}))
		case "redbag":
			kind := "unsupported"
			if s.redBags {
				kind = "redbag"
			}
			part := messagePart(kind, jsjson.Member{Key: "description", Value: text(o, "description")})
			if raw, present := o.Get("platformRecipientIds"); present && kind == "redbag" {
				ids := []any{}
				claimable := false
				if list, ok := raw.([]any); ok {
					for _, entry := range list {
						platform, ok := entry.(string)
						if !ok || !validWireIdentity(platform) || platform == "0" || strings.IndexFunc(platform, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
							ids, claimable = []any{}, false
							break
						}
						target := s.sender(platform)
						if platform == s.account {
							target, claimable = "bot", true
						}
						ids = append(ids, target)
					}
				}
				_ = part.Set("recipientIds", ids)
				_ = part.Set("claimable", claimable)
			}
			parts = append(parts, part)
		case "mention":
			target := text(o, "platformUserId")
			if !validWireIdentity(target) {
				return nil, errors.New("external_adapter_parts_invalid")
			}
			if target != "all" {
				target = s.sender(target)
			}
			parts = append(parts, messagePart("mention", jsjson.Member{Key: "userId", Value: target}))
		case "media":
			asset, media := text(o, "assetId"), text(o, "mediaType")
			if !strings.HasPrefix(asset, "ob:media:") || media != "image/unknown" {
				return nil, errors.New("external_adapter_parts_invalid")
			}
			parts = append(parts, messagePart("media",
				jsjson.Member{Key: "assetId", Value: asset}, jsjson.Member{Key: "mediaType", Value: media}))
		default:
			return nil, errors.New("external_adapter_parts_invalid")
		}
	}
	return parts, nil
}

func messagePart(kind string, fields ...jsjson.Member) *jsjson.Object {
	part, _ := jsjson.NewObject(fields...)
	_ = part.Set("type", kind)
	return part
}
