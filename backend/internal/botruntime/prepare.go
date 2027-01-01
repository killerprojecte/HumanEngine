package botruntime

import (
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"strings"
)

func (r *Runtime) prepareTurn(t *turn, f *turnFrame, issues *int) error {
	c, s, cfg := t.context, t.state, t.settings
	if valid, err := r.eligible(c); err != nil {
		return err
	} else if !valid {
		t.result.Status = "cancelled"
		t.result.Reason = "context_ineligible"
		return nil
	}
	s.mu.Lock()
	if c.Mode == "real" {
		r.trimLocked(s, false)
	}
	t.version = t.topic.version.Load()
	t.initialMessageIDs = map[string]bool{}
	for _, message := range s.messages {
		t.initialMessageIDs[idOf(message)] = true
	}
	for body, record := range s.byBody {
		t.records[body] = record
	}
	admitted := map[string]bool(nil)
	if cfg.TopicAdmissionEnabled {
		admitted = map[string]bool{}
		for _, id := range t.topic.messageIDs {
			if _, deferred := s.routing.Deferred.Get(id); !deferred {
				admitted[id] = true
			}
		}
		for _, e := range s.routing.Acknowledged.Entries() {
			if e.Value == t.topic.id {
				admitted[e.Key] = true
			}
		}
	}
	candidates := filterMessages(s.messages, func(m *Object) bool {
		return get(m, "status") == "available" && !s.recalled[idOf(m)] && (admitted == nil || admitted[idOf(m)])
	})
	r.publishLocked(s)
	s.mu.Unlock()
	candidates, readErr := r.unrecalled(s, candidates)
	if readErr != nil {
		return readErr
	}
	extensions := r.exts()
	var authority any
	var err error
	if cfg.PromptContextWindowEnabled {
		authority, err = r.promptAuthority(t, nil)
		if err != nil {
			return err
		}
		authorityText, err := jsjson.Stringify(authority)
		if err != nil {
			return err
		}
		c.AddScopedValidation(func(scope ReadAuthority) (bool, error) {
			current, e := r.promptAuthorityUsing(t, scope)
			if e != nil {
				return false, e
			}
			text, e := jsjson.Stringify(current)
			return text == authorityText, e
		})
		if c.Mode == "real" {
			c.AddValidation(func() bool {
				c.mu.Lock()
				sourceTimes := append([]float64{}, c.sourceTimes...)
				c.mu.Unlock()
				cutoff := r.services.Clock.Now() - r.lifetime(cfg)
				for _, at := range sourceTimes {
					if !(at >= cutoff) {
						return false
					}
				}
				return true
			})
		}
	}
	window := cfg.Window
	window.Enabled = cfg.PromptContextWindowEnabled
	plannerRole := r.plannerRole(t, candidates)
	participationScope := "participation"
	if plannerRole != "planner" {
		participationScope = plannerRole + ":participation"
	}
	participationKey, _ := jsjson.Stringify([]any{c.Mode, c.Scene.ID, t.topic.id, participationScope})
	recent, compacted, err := r.selectWindow(participationKey, candidates, window, authority, nil, cfg.CacheEnabled && window.Enabled)
	if err != nil {
		return err
	}
	c.setSources(append(append([]*Object(nil), recent...), compacted.rows...))
	c.AddScopedValidation(func(scope ReadAuthority) (bool, error) {
		c.mu.Lock()
		captured := append([]*Object{}, c.sources...)
		c.mu.Unlock()
		return scope.ValidateSources(c.Scene, captured, nil)
	})
	manual := []string{}
	learned := []any{}
	for _, e := range extensions {
		p := ""
		if e.ContextPrompt != nil {
			p, err = e.ContextPrompt(c)
			if err != nil {
				return err
			}
		}
		manual = append(manual, p)
		if e.ContextData != nil {
			data, e := e.ContextData(c)
			if e != nil {
				return e
			}
			if truthy(data) {
				learned = append(learned, data)
			}
		}
	}
	manualContext := strings.Join(manual, "\n")
	projection := r.contextProjection(c.Scene.ID, cfg)
	if cfg.PromptContextWindowEnabled {
		for _, m := range recent {
			if _, err := projection.Project(obj("evidenceId", "message:"+idOf(m), "value", m)); err != nil {
				return err
			}
		}
	}
	if _, err = projection.Project(objects(recent)); err != nil {
		return err
	}
	imageContext := []any{}
	s.mu.Lock()
	topicIDs := append([]string{}, t.topic.messageIDs...)
	s.mu.Unlock()
	current := filterMessages(recent, func(m *Object) bool { return contains(topicIDs, idOf(m)) })
	priority := []string{}
	missingQuotes := []string{}
	var recentIDs map[string]bool
	for i := len(current) - 1; i >= 0; i-- {
		id := str(get(current[i], "replyToId"))
		if id != "" {
			priority = append(priority, id)
			if c.Mode == "real" && get(current[i], "origin") == "live" && get(current[i], "senderId") != "bot" {
				if c.managedVisionQuotes == nil {
					c.managedVisionQuotes = make(map[string]bool)
				}
				c.managedVisionQuotes[id] = true
			}
			if c.Mode == "real" && len(missingQuotes) < 4 {
				if recentIDs == nil {
					recentIDs = messageIDs(recent)
				}
				if !recentIDs[id] {
					recentIDs[id] = true
					recalled, err := r.recalled(s, id)
					if err != nil {
						return err
					}
					if !recalled {
						missingQuotes = append(missingQuotes, id)
					}
				}
			}
		}
	}
	for i := len(current) - 1; i >= 0; i-- {
		priority = append(priority, idOf(current[i]))
	}
	for i := len(recent) - 1; i >= 0; i-- {
		priority = append(priority, idOf(recent[i]))
	}
	c.ImagePriorityIDs = unique(priority)
	fastRedBag := c.Mode == "real" && r.isUrgentRedBagWake(t, recent)
	images := recent[:len(recent):len(recent)]
	if !fastRedBag && c.Mode == "real" && len(missingQuotes) > 0 {
		output, e := r.readWithRequestedTracking(t, c.root, "messages.get", obj("ids", stringArray(missingQuotes)), false)
		if e != nil {
			return e
		}
		for _, m := range array(get(output, "items")) {
			if o, ok := m.(*Object); ok {
				images = append(images, o)
			}
		}
	}
	hasImages := false
	if !fastRedBag {
		for _, m := range images {
			for _, p := range array(get(m, "parts")) {
				media := str(get(p, "mediaType"))
				hasImages = hasImages || get(p, "type") == "media" && (media == "image" || strings.HasPrefix(strings.ToLower(media), "image/"))
			}
		}
	}
	if hasImages {
		for _, e := range extensions {
			if valid, err := r.eligible(c); err != nil {
				return err
			} else if !valid {
				t.result.Status = "cancelled"
				t.result.Reason = "context_cancelled"
				return nil
			}
			if e.DescribeImages != nil {
				out, err := trackedWithin(r, c.root, func(settle func(any, error)) { e.DescribeImages(c.root, c, images, settle) })
				if err != nil {
					return err
				}
				if truthy(out) {
					imageContext = append(imageContext, out)
				}
			}
		}
	}
	if valid, err := r.eligible(c); err != nil {
		return err
	} else if !valid {
		t.result.Status = "cancelled"
		t.result.Reason = "context_cancelled"
		return nil
	}
	learned = append(learned, imageContext...)
	extensionDependencies := c.dependencyIDs()
	c.setDependencies(extensionDependencies, recent)
	f.extensions = extensions
	f.authority = authority
	f.admitted = admitted
	f.window = window
	f.participationKey = participationKey
	f.plannerRole = plannerRole
	f.recent, f.participationCompacted = recent, compacted
	f.manualContext = manualContext
	f.projection = projection
	f.imageContext = imageContext
	f.quoteCandidates = images
	f.fastRedBag = fastRedBag
	f.learned = learned
	f.extensionDependencies = extensionDependencies
	f.proceed = true
	return nil
}
