package externaladapter

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/botruntime"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
)

const redBagTool = "redbag.claim"

var redBagDefinition, _ = jsjson.Parse(`{"name":"redbag.claim","effect":"action","description":"Attempt to claim a real incoming red bag from the current conversation. Use its message ID from a redbag message part. Never invent IDs, modify wallet agreements, claim your own packet, claim an exclusive packet for another recipient, or claim the same packet twice. A claim is confirmed only by a claimed receipt; amountFen is in fen. A confirmed claim triggers a natural thank-you through Replyer by default; set replyOnSuccess to false only for an intentionally silent claim. An unsuccessful claim alone does not send a chat message.","inputSchema":{"type":"object","properties":{"messageId":{"type":"string","minLength":1},"replyOnSuccess":{"type":"boolean","default":true,"description":"Whether to thank the sender after confirmed receipt. Defaults to true; false means intentionally silent."}},"required":["messageId"],"additionalProperties":false}}`)

type redBagSession struct {
	mu                 sync.Mutex
	epoch              uint64
	probeDone          chan struct{}
	checked, supported bool
	candidates         map[string]string
	scenes             map[string]bool
	attempts           map[string]bool
}

func newRedBagSession() *redBagSession {
	return &redBagSession{candidates: map[string]string{}, scenes: map[string]bool{}, attempts: map[string]bool{}}
}

func (b *redBagSession) reset() {
	b.mu.Lock()
	b.epoch++
	b.probeDone = nil
	b.checked, b.supported = false, false
	clear(b.candidates)
	clear(b.scenes)
	b.mu.Unlock()
}

// Reserve once at physical admission. Reconnect cannot inherit support or
// unattempted sources, and ambiguous attempts must not be repeated.
func (b *redBagSession) reserve(epoch uint64, id, receivedAt string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.epoch != epoch || !b.supported || receivedAt == "" || b.candidates[id] != receivedAt || b.attempts[id] {
		return false
	}
	b.attempts[id] = true
	return true
}

// The stored live source must match this connection's event timestamp. An old
// durable row replayed by a restarted peer cannot become a new claim target.
func (b *redBagSession) remember(row *jsjson.Object) {
	id := text(row, "id")
	if _, exists := b.candidates[id]; !exists {
		b.candidates[id] = text(row, "receivedAt")
	}
	b.scenes[text(row, "sceneId")] = true
}

func hasClaimableRedBag(row *jsjson.Object) bool {
	raw, _ := row.Get("parts")
	parts, _ := raw.([]any)
	for _, raw := range parts {
		p, _ := raw.(*jsjson.Object)
		if p != nil && text(p, "type") == "redbag" {
			// LumaQwQ resolves message_id to the first wallet element.
			return getRedBagClaimable(p)
		}
	}
	return false
}

// If recipient IDs are present this is an exclusive red bag. Only the host
// computes claimable from its account identity; malformed or unknown lists
// are not eligible. Ordinary legacy red bags have neither field.
func getRedBagClaimable(part *jsjson.Object) bool {
	if _, exclusive := part.Get("recipientIds"); exclusive {
		value, _ := part.Get("claimable")
		return value == true
	}
	return true
}

func redBagObject(fields ...jsjson.Member) *jsjson.Object {
	o, _ := jsjson.NewObject(fields...)
	return o
}
func redBagStatus(status string) *jsjson.Object {
	return redBagObject(jsjson.Member{Key: "status", Value: status})
}

// Discover the optional extension only on an actual incoming red bag, not on
// ordinary SnowLuma connections. The guest supplies an intentionally invalid
// request, and a successful claim must never be used for capability discovery.
func (s *httpSession) observeRedBag(ctx context.Context, row *jsjson.Object) {
	b := s.redBags
	for {
		b.mu.Lock()
		if b.checked {
			if b.supported {
				b.remember(row)
			}
			b.mu.Unlock()
			return
		}
		epoch := b.epoch
		if pending := b.probeDone; pending != nil {
			b.mu.Unlock()
			select {
			case <-pending:
				b.mu.Lock()
				current := b.epoch == epoch
				b.mu.Unlock()
				if !current {
					return
				}
				continue
			case <-ctx.Done():
				return
			case <-s.life.Done():
				return
			}
		}
		pending := make(chan struct{})
		b.probeDone = pending
		b.mu.Unlock()
		call, stop := context.WithTimeout(ctx, 2*time.Second)
		supported := s.probeRedBag(call)
		stop()
		b.mu.Lock()
		if b.epoch == epoch && b.probeDone == pending {
			b.probeDone = nil
			b.checked, b.supported = true, supported && s.life.Err() == nil
			if b.supported {
				b.remember(row)
			}
		}
		close(pending)
		b.mu.Unlock()
		return
	}
}

func (s *httpSession) probeRedBag(ctx context.Context) bool {
	wire, err := s.invoke(ctx, "adapterRedBagProbe", nil)
	if err != nil {
		return false
	}
	action, err := oneBotActionEnvelope(wire)
	if err != nil || action.Action != "grab_red_bag" {
		return false
	}
	params, err := guestObject(action.Params)
	if err != nil || params.Len() != 0 {
		return false
	}
	raw, err := s.oneBotRead(ctx, action.Action, action.Params, nil)
	if err != nil {
		return false
	}
	wire, err = s.invoke(ctx, "adapterRedBagProbeResult", struct {
		Response json.RawMessage `json:"response"`
	}{raw})
	if err != nil {
		return false
	}
	result, err := guestObject(wire)
	if err != nil {
		return false
	}
	v, _ := result.Get("supported")
	return v == true
}

func (s *httpSession) redBagAvailable(c *botruntime.TurnContext) bool {
	if c.Mode != "real" || c.Scene.AdapterID != s.profile.adapter || c.Scene.AccountID != s.profile.account || s.life.Err() != nil || (s.ws != nil && !s.ws.Ready()) {
		return false
	}
	b := s.redBags
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.supported && b.scenes[c.Scene.ID]
}

func (s *httpSession) redBagExtension() *botruntime.Extension {
	return &botruntime.Extension{
		ToolsForTurn: func(c *botruntime.TurnContext) []*jsjson.Object {
			if s.redBagAvailable(c) {
				return []*jsjson.Object{redBagDefinition.(*jsjson.Object).Clone()}
			}
			return nil
		},
		Execute: func(ctx context.Context, name string, args any, c *botruntime.TurnContext, settle func(any, error)) {
			if name != redBagTool {
				settle(nil, errors.New("tool_unavailable"))
				return
			}
			out, err := s.claimRedBag(ctx, c, args)
			settle(out, err)
		},
	}
}

func (s *httpSession) claimRedBag(ctx context.Context, turn *botruntime.TurnContext, args any) (*jsjson.Object, error) {
	input, ok := args.(*jsjson.Object)
	if !ok || input.Len() < 1 || input.Len() > 2 {
		return redBagStatus("rejected"), nil
	}
	replyOnSuccess := true
	if input.Len() == 2 {
		raw, _ := input.Get("replyOnSuccess")
		flag, valid := raw.(bool)
		if !valid {
			return redBagStatus("rejected"), nil
		}
		replyOnSuccess = flag
	}
	id := text(input, "messageId")
	if id == "" || !s.redBagAvailable(turn) {
		return redBagStatus("unavailable"), nil
	}
	// Only an actual native live source observed by this connection may be
	// claimed, not an arbitrary model-created ID or a remote history record.
	receivedAt := ""
	for _, row := range turn.Sources() {
		if text(row, "id") == id && text(row, "sceneId") == turn.Scene.ID && text(row, "status") == "available" && text(row, "origin") == "live" && text(row, "senderId") != "bot" && hasClaimableRedBag(row) {
			receivedAt = text(row, "receivedAt")
			break
		}
	}
	if receivedAt == "" {
		return redBagStatus("rejected"), nil
	}
	b := s.redBags
	b.mu.Lock()
	epoch := b.epoch
	candidate, attempted := b.candidates[id], b.attempts[id]
	b.mu.Unlock()
	if attempted {
		return redBagStatus("already_attempted"), nil
	}
	if candidate != receivedAt {
		return redBagStatus("unavailable"), nil
	}
	platform, err := platformMessage(turn.Scene.SceneRef, id)
	if err != nil {
		return redBagStatus("rejected"), nil
	}
	n, err := strconv.ParseInt(platform, 10, 32)
	if err != nil || n == 0 {
		return redBagStatus("rejected"), nil
	}
	done, ok := s.work.Start()
	if !ok {
		return redBagStatus("unavailable"), nil
	}
	defer done()
	call, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.life, cancel)
	defer func() { stop(); cancel() }()
	wire, err := s.invoke(call, "adapterRedBagClaim", map[string]string{"message": platform})
	if err != nil {
		return redBagStatus("unavailable"), nil
	}
	action, err := oneBotActionEnvelope(wire)
	if err != nil || action.Action != "grab_red_bag" {
		return redBagStatus("rejected"), nil
	}
	params, err := guestObject(action.Params)
	if err != nil || params.Len() != 2 {
		return redBagStatus("rejected"), nil
	}
	claimID, _ := params.Get("message_id")
	agreement, _ := params.Get("auto_accept_agreement")
	if claimID != float64(n) || agreement != false {
		return redBagStatus("rejected"), nil
	}

	// Add the actual source dependency, then revalidate at physical admission.
	// Reserve the attempt only once; never retry an unknown wallet outcome.
	turn.AddDependency(id)
	sent := false
	raw, err := s.oneBotRead(call, action.Action, action.Params, func(context.Context) error {
		valid, e := turn.Eligible()
		if e != nil {
			return e
		}
		if !valid || call.Err() != nil || s.life.Err() != nil {
			return errors.New("redbag_source_unavailable")
		}
		if !b.reserve(epoch, id, receivedAt) {
			return errors.New("redbag_unavailable")
		}
		sent = true
		return nil
	})
	if err != nil {
		if sent {
			return redBagStatus("unknown"), nil
		}
		return redBagStatus("unavailable"), nil
	}
	wire, err = s.invoke(call, "adapterRedBagReceipt", struct {
		Account  string          `json:"account"`
		Response json.RawMessage `json:"response"`
	}{s.profile.account, raw})
	if err != nil {
		return redBagStatus("unknown"), nil
	}
	out, err := guestObject(wire)
	if err != nil {
		return redBagStatus("unknown"), nil
	}
	status := text(out, "status")
	switch status {
	case "claimed", "not_confirmed", "failed", "unknown":
		// Only project the fixed receipt fields; the guest never supplies wallet data.
	case "unsupported":
		b.mu.Lock()
		if b.epoch == epoch {
			b.supported = false
		}
		b.mu.Unlock()
	default:
		return redBagStatus("unknown"), nil
	}
	result := redBagStatus(status)
	_ = result.Set("sourceMessageId", id)
	for _, key := range []string{"resultCode", "retcode"} {
		if value, ok := out.Get(key); ok {
			if n, ok := value.(float64); ok {
				_ = result.Set(key, n)
			}
		}
	}
	if status == "claimed" {
		amount := text(out, "amountFen")
		n, err := strconv.ParseUint(amount, 10, 64)
		if err != nil || n == 0 {
			return redBagStatus("unknown"), nil
		}
		_ = result.Set("amountFen", amount)
		_ = result.Set("replyOnSuccess", replyOnSuccess)
	}
	return result, nil
}
