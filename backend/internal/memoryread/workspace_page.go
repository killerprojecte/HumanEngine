package memoryread

import (
	"container/heap"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertionauthority"
	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
)

type workspaceOrder struct {
	rows    []assertions.WorkspaceRank
	compare func(string, string) (int, error)
	err     error
}

func (q *workspaceOrder) Len() int      { return len(q.rows) }
func (q *workspaceOrder) Swap(i, j int) { q.rows[i], q.rows[j] = q.rows[j], q.rows[i] }
func (q *workspaceOrder) Push(v any)    { q.rows = append(q.rows, v.(assertions.WorkspaceRank)) }
func (q *workspaceOrder) Pop() any {
	n := len(q.rows) - 1
	v := q.rows[n]
	q.rows[n] = assertions.WorkspaceRank{}
	q.rows = q.rows[:n]
	return v
}
func (q *workspaceOrder) Less(i, j int) bool { return q.before(q.rows[i], q.rows[j]) }

func (q *workspaceOrder) before(a, b assertions.WorkspaceRank) bool {
	if q.err != nil {
		return false
	}
	order := 0
	if a.LearnedAt != b.LearnedAt {
		order, q.err = q.compare(b.LearnedAt, a.LearnedAt)
	}
	if q.err == nil && order == 0 && a.ID != b.ID {
		order, q.err = q.compare(a.ID, b.ID)
	}
	if order == 0 {
		return a.RowID > b.RowID
	}
	return order < 0
}

// WorkspacePage ranks metadata first, then walks it until it proves the
// original visible window plus one more qualifying candidate. Invalid candidates
// never count towards the window, and sanitize never publishes unproven bytes.
func (s *Service) WorkspacePage(input Input, limit int, match func(*assertions.Object) bool) (out []*assertions.Object, limited bool, err error) {
	next, err := s.workspaceNext(input)
	if err != nil {
		return nil, false, err
	}
	err = s.reader.WithSupportReadStatements(func(r *assertions.Reader) error {
		a, err := assertionauthority.New(r, s.options)
		if err != nil {
			return err
		}
		for {
			rank, ok, err := next(a)
			if err != nil {
				return err
			}
			if !ok {
				break
			}
			record, err := r.WorkspaceRankedRecord(input, rank.RowID)
			if err != nil {
				return err
			}
			if record == nil || !match(record) {
				continue
			}
			ok, err = a.Supported(record)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			ok, err = a.CurrentApplicable(record)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			if len(out) == limit {
				limited = true
				return nil
			}
			visible, err := a.Sanitize(record)
			if err != nil {
				return err
			}
			out = append(out, visible)
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return out, limited, nil
}

type nextWorkspaceRank func(*assertionauthority.Authority) (assertions.WorkspaceRank, bool, error)

func (s *Service) workspaceNext(input Input) (nextWorkspaceRank, error) {
	if s.options.CanonicalWorkspaceOrder {
		ranks, seek, err := s.reader.WorkspaceRankPlan(input)
		if err != nil {
			return nil, err
		}
		if !seek {
			return s.workspaceHeap(ranks, nil)
		}
		next := s.workspaceCanonicalNext(input)
		if len(ranks) == 0 {
			return next, nil
		}
		return s.workspaceHeap(ranks, next)
	}
	ranks, err := s.reader.WorkspaceRanks(input)
	if err != nil {
		return nil, err
	}
	return s.workspaceHeap(ranks, nil)
}

// Merge the next indexed rank with the locale-aware heap. A single legacy
// import must not turn the entire scene into decoded ICU sort inputs.
// The stream is unbounded: rejected candidates never consume the page.
func (s *Service) workspaceHeap(ranks []assertions.WorkspaceRank, next nextWorkspaceRank) (nextWorkspaceRank, error) {
	queue := &workspaceOrder{rows: ranks, compare: s.options.Compare}
	heap.Init(queue)
	if queue.err != nil {
		return nil, queue.err
	}
	var current assertions.WorkspaceRank
	var ready bool
	return func(a *assertionauthority.Authority) (assertions.WorkspaceRank, bool, error) {
		if !ready && next != nil {
			var err error
			current, ready, err = next(a)
			if err != nil {
				return assertions.WorkspaceRank{}, false, err
			}
			if !ready {
				next = nil
			}
		}
		if ready && (queue.Len() == 0 || queue.before(current, queue.rows[0])) {
			ready = false
			return current, true, queue.err
		}
		if queue.err != nil {
			return assertions.WorkspaceRank{}, false, queue.err
		}
		if queue.Len() == 0 {
			return assertions.WorkspaceRank{}, false, nil
		}
		rank := heap.Pop(queue).(assertions.WorkspaceRank)
		return rank, true, queue.err
	}, nil
}

func (s *Service) workspaceCanonicalNext(input Input) nextWorkspaceRank {
	// A physical seek batch, not a visibility or work cap. Continue
	// seeking for as long as disqualified candidates occupy the prefix.
	const stride = 32
	var after *assertions.WorkspaceRank
	var pending []assertions.WorkspaceRank
	var end bool
	return func(a *assertionauthority.Authority) (assertions.WorkspaceRank, bool, error) {
		if len(pending) == 0 && !end {
			var err error
			pending, err = s.reader.CanonicalWorkspaceRanks(input, after, stride)
			if err != nil {
				return assertions.WorkspaceRank{}, false, err
			}
			if len(pending) > 1 && s.reader.UsesPinnedRead() {
				// Canonical rank IDs are storage keys. Only prefetch inputs;
				// all visibility and sanitization checks still run in order.
				ids := make([]string, len(pending))
				for i, rank := range pending {
					ids[i] = rank.ID
				}
				a.PrimeDirectoryProofs(ids)
			}
			end = len(pending) < stride
		}
		if len(pending) == 0 {
			return assertions.WorkspaceRank{}, false, nil
		}
		item := pending[0]
		pending = pending[1:]
		after = &item
		return item, true, nil
	}
}
