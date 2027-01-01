package app

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/botruntime"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/messagerelations"
	"github.com/killerprojecte/HumanEngine/backend/internal/observability"
	"github.com/killerprojecte/HumanEngine/backend/internal/quiescence"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
	"github.com/killerprojecte/HumanEngine/backend/internal/replytrace"
	"github.com/killerprojecte/HumanEngine/backend/internal/socialstate"
)

const maxPendingSocialTurns = 256

type pendingTurnSocial struct {
	speakerID           string
	displayName         string
	messageID           string
	text                string
	openLoopSummary     string
	displaced           []socialstate.DisplacedMessage
	activeSpeakerLabels []string
}

type socialRuntimeBinding struct {
	store    *socialstate.Store
	logs     observability.Emitter
	settings *settingsSnapshot
	work     quiescence.Group

	mu           sync.Mutex
	pending      map[string]pendingTurnSocial
	pendingOrder []string
	windowTop    map[string]string
}

func newSocialRuntimeBinding(store *socialstate.Store, logs observability.Emitter) *socialRuntimeBinding {
	return &socialRuntimeBinding{
		store:     store,
		logs:      logs,
		pending:   make(map[string]pendingTurnSocial),
		windowTop: make(map[string]string),
	}
}

func (b *socialRuntimeBinding) SetSettings(settings *settingsSnapshot) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.settings = settings
	b.mu.Unlock()
}

func (b *socialRuntimeBinding) cacheAllowed() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	s := b.settings
	b.mu.Unlock()
	return s == nil || s.enabled("cacheEnabled")
}

func (b *socialRuntimeBinding) CloseAndWait(ctx context.Context) error {
	if b == nil {
		return nil
	}
	return b.work.Wait(ctx)
}

func pendingTurnKey(sceneID, turnID string) string {
	return sceneID + "\x00" + turnID
}

func parseMessageSentAtMS(m *jsjson.Object) int64 {
	if m == nil {
		return 0
	}
	switch raw := recallField(m, "sentAt").(type) {
	case string:
		if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return t.UnixMilli()
		}
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return n
		}
	case float64:
		return int64(raw)
	}
	return 0
}

func (a *Application) recordInboundRelation(msg *jsjson.Object, sceneID string) {
	if a == nil || a.MessageRelations == nil || msg == nil || sceneID == "" || strings.HasPrefix(sceneID, "sim") {
		return
	}
	msgID, _ := recallField(msg, "id").(string)
	if msgID == "" {
		return
	}
	senderID, _ := recallField(msg, "senderId").(string)
	replyToID, _ := recallField(msg, "replyToId").(string)
	status, _ := recallField(msg, "status").(string)
	dir := "inbound"
	if senderID == "bot" {
		dir = "outbound"
	}
	_ = a.MessageRelations.RecordInbound(context.Background(), messagerelations.Row{
		SceneID:          sceneID,
		MessageID:        msgID,
		SenderID:         senderID,
		ReplyToMessageID: replyToID,
		Direction:        dir,
		Status:           status,
		SentAtMS:         parseMessageSentAtMS(msg),
	})
}

func (a *Application) recordTurnMessageRelations(trace replytrace.Trace) {
	if a == nil || a.MessageRelations == nil || trace.SceneID == "" || strings.HasPrefix(trace.SceneID, "sim") {
		return
	}
	deliveries := make([]messagerelations.DeliveryBinding, 0, len(trace.Deliveries))
	for _, d := range trace.Deliveries {
		deliveries = append(deliveries, messagerelations.DeliveryBinding{
			MessageID: d.MessageID,
			SentAtMS:  d.SentAtMS,
		})
	}
	_ = a.MessageRelations.BindTurnAndDeliveries(context.Background(), trace.SceneID, trace.TurnID, trace.TargetIDs, deliveries)
}

func (a *Application) socialPlannerContext(c *botruntime.TurnContext, targets []*jsjson.Object) (any, error) {
	if a.Social == nil || c.Mode != "real" {
		return nil, nil
	}
	for _, t := range targets {
		a.recordInboundRelation(t, c.Scene.ID)
	}
	if c.Scene.LearningEnabled && a.freeFormLearningRejection(c) == "" {
		a.stageTurnSocialObservation(c, targets)
	}

	speakers := make([]string, 0, len(targets))
	var combined strings.Builder
	for _, m := range targets {
		sender, _ := recallField(m, "senderId").(string)
		if sender == "" || sender == "bot" {
			continue
		}
		speakers = append(speakers, sender)
		if txt := memoryMessageText(m); txt != "" {
			if combined.Len() > 0 {
				combined.WriteByte(' ')
			}
			combined.WriteString(txt)
		}
	}
	pace := socialstate.ClassifyTurnPace(combined.String())
	return runExperiencePlanner(context.Background(), c, a.Engine.TurnRead, func() (any, error) {
		snap, err := a.Social.SnapshotForTurn(context.Background(), c.Scene.ID, speakers, pace)
		if err != nil || snap == nil {
			return nil, err
		}
		return snap, nil
	})
}

func (a *Application) stageTurnSocialObservation(c *botruntime.TurnContext, targets []*jsjson.Object) {
	if a.SocialBinding == nil || c.TurnID == "" {
		return
	}
	retainText := a.SocialBinding.cacheAllowed()
	var chosen pendingTurnSocial
	for i := len(targets) - 1; i >= 0; i-- {
		m := targets[i]
		sender, _ := recallField(m, "senderId").(string)
		if sender == "" || sender == "bot" {
			continue
		}
		chosen.speakerID = sender
		chosen.displayName, _ = recallField(m, "senderDisplayName").(string)
		chosen.messageID, _ = recallField(m, "id").(string)
		chosen.text = memoryMessageText(m)
		if retainText {
			chosen.openLoopSummary = socialstate.DetectOpenLoopSummary(chosen.text)
		}
		break
	}
	sources := c.Sources()
	labels := []string{}
	seenLabel := map[string]bool{}
	for _, src := range sources {
		a.recordInboundRelation(src, c.Scene.ID)
		name, _ := recallField(src, "senderDisplayName").(string)
		if name == "" {
			name, _ = recallField(src, "senderId").(string)
		}
		if name != "" && name != "bot" && !seenLabel[name] && len(labels) < 8 {
			seenLabel[name] = true
			labels = append(labels, name)
		}
	}
	chosen.activeSpeakerLabels = labels

	a.SocialBinding.mu.Lock()
	defer a.SocialBinding.mu.Unlock()
	if retainText && len(sources) > 0 {
		headID, _ := recallField(sources[0], "id").(string)
		prevHead := a.SocialBinding.windowTop[c.Scene.ID]
		if headID != "" && prevHead != "" && prevHead != headID && len(sources) >= 4 {
			limit := min(2, len(sources))
			for i := 0; i < limit; i++ {
				m := sources[i]
				id, _ := recallField(m, "id").(string)
				name, _ := recallField(m, "senderDisplayName").(string)
				if name == "" {
					name, _ = recallField(m, "senderId").(string)
				}
				if txt := memoryMessageText(m); txt != "" {
					chosen.displaced = append(chosen.displaced, socialstate.DisplacedMessage{
						MessageID: id,
						Speaker:   name,
						Excerpt:   txt,
					})
				}
			}
		}
		if headID != "" {
			a.SocialBinding.windowTop[c.Scene.ID] = headID
		}
	}
	if chosen.speakerID != "" || len(chosen.displaced) > 0 {
		key := pendingTurnKey(c.Scene.ID, c.TurnID)
		if _, exists := a.SocialBinding.pending[key]; !exists {
			if len(a.SocialBinding.pendingOrder) >= maxPendingSocialTurns {
				oldest := a.SocialBinding.pendingOrder[0]
				a.SocialBinding.pendingOrder = a.SocialBinding.pendingOrder[1:]
				delete(a.SocialBinding.pending, oldest)
			}
			a.SocialBinding.pendingOrder = append(a.SocialBinding.pendingOrder, key)
		}
		a.SocialBinding.pending[key] = chosen
	}
}

func (a *Application) socialRecallPreparation() func(context.Context, *recovery.WriteSession, botruntime.ReadAuthority, botruntime.Scene, string) (func() error, error) {
	return func(_ context.Context, ws *recovery.WriteSession, _ botruntime.ReadAuthority, scene botruntime.Scene, id string) (func() error, error) {
		if ws != nil && scene.ID != "" && id != "" {
			if err := socialstate.ScrubRecalledMessageInSession(ws, scene.ID, id); err != nil {
				return nil, err
			}
			var hasRel bool
			if rows, e := ws.Query("SELECT 1 FROM sqlite_master WHERE type='table' AND name='message_relations_index'"); e == nil {
				hasRel = rows.Next()
				_ = rows.Close()
			}
			if hasRel {
				_, _ = ws.Exec("UPDATE message_relations_index SET status='recalled' WHERE scene_id=? AND message_id=?", scene.ID, id)
			}
		}
		return func() error { return nil }, nil
	}
}

func (a *Application) socialExtension() *botruntime.Extension {
	return &botruntime.Extension{
		PlannerContextData: a.socialPlannerContext,
		Received: func(msg *jsjson.Object, scene botruntime.Scene) error {
			if scene.Kind != "simulation" {
				a.recordInboundRelation(msg, scene.ID)
			}
			return nil
		},
		Sent: func(scene botruntime.Scene, turnID string, _ string) {
			if a.SocialBinding == nil || turnID == "" || !scene.LearningEnabled || scene.Kind == "simulation" {
				return
			}
			key := pendingTurnKey(scene.ID, turnID)
			a.SocialBinding.mu.Lock()
			staged, ok := a.SocialBinding.pending[key]
			delete(a.SocialBinding.pending, key)
			a.SocialBinding.mu.Unlock()
			if !ok {
				return
			}
			done, admitted := a.SocialBinding.work.Start()
			if !admitted {
				return
			}
			go func() {
				defer done()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				err := a.Social.RecordConfirmedInteraction(ctx, socialstate.InteractionObservation{
					SceneID:             scene.ID,
					TurnID:              turnID,
					SpeakerID:           staged.speakerID,
					DisplayName:         staged.displayName,
					MessageID:           staged.messageID,
					Text:                staged.text,
					OpenLoopSummary:     staged.openLoopSummary,
					DisplacedExcerpts:   staged.displaced,
					ActiveSpeakerLabels: staged.activeSpeakerLabels,
				})
				if err != nil {
					a.emitEvent(observability.Event{
						Level:      "warn",
						Module:     "memory",
						Code:       "social_state_update_failed",
						SceneID:    scene.ID,
						TurnID:     turnID,
						Diagnostic: observability.Failed("Social state update failed", "memory.social_state", "social_state_update_failed", err),
					})
				}
			}()
		},
		Recalled: func(sceneID, messageID string) error {
			if a.SocialBinding == nil {
				return nil
			}
			done, admitted := a.SocialBinding.work.Start()
			if !admitted {
				return nil
			}
			go func() {
				defer done()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = a.Social.ScrubRecalledMessage(ctx, sceneID, messageID)
			}()
			return nil
		},
	}
}
