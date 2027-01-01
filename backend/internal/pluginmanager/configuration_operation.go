package pluginmanager

import (
	"context"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
)

type configurationSession struct {
	builtinPolicy BuiltinPolicy
	validate      func(*jsjson.Object) error
	prepare       func() (any, error)
	close         func()
}

// beginConfiguration scopes the V2 builtin/WASM policy across configuration phases.
func (m *Manager) beginConfiguration(ctx context.Context, _ string, i *item, input, previous *jsjson.Object, requestID string) (*configurationSession, error) {
	policy := i.policy
	closePolicy := func() {}
	if policy.Configure != nil {
		policy, closePolicy = policy.Configure()
	}
	if _, err := inspectBuiltinPolicy(ctx, i, policy, "validate", input, previous, requestID); err != nil {
		closePolicy()
		return nil, err
	}
	var value any
	return &configurationSession{
		builtinPolicy: policy,
		validate: func(previous *jsjson.Object) error {
			result, err := inspectBuiltinPolicy(ctx, i, policy, "validate", input, previous, requestID)
			if err != nil {
				return err
			}
			value, err = jsjson.Parse(string(result.Config))
			return err
		},
		prepare: func() (any, error) { return value, nil },
		close:   closePolicy,
	}, nil
}
