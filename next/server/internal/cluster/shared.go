package cluster

import (
	"context"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/snapshot"
)

// slotRef names the slots of one kind of one id.
type slotRef struct {
	kind string
	id   int64
}

// SharedSlots are the Slots whose counts the node's concurrent readers share.
// Taking slots, and InUse, still ask Redis every time.
type SharedSlots struct {
	*Slots
	counts *snapshot.Shared[slotRef, int]
}

var (
	_ core.PickSlots   = (*SharedSlots)(nil)
	_ core.LeasedSlots = (*SharedSlots)(nil)
)

// Shared is s for the gateway, whose requests share their reads of the slots
// in use.
func (s *Slots) Shared() *SharedSlots {
	return &SharedSlots{Slots: s, counts: snapshot.NewShared(snapshot.LiveAge, s.count)}
}

// InUseMany implements core.PickSlots: at most snapshot.LiveAge old.
func (s *SharedSlots) InUseMany(ctx context.Context, kind string, ids []int64) (map[int64]int, error) {
	return inUseBy(ctx, s.counts.Get, kind, ids)
}

// InUseNow implements core.PickSlots.
func (s *SharedSlots) InUseNow(ctx context.Context, kind string, ids []int64) (map[int64]int, error) {
	return inUseBy(ctx, s.counts.Fresh, kind, ids)
}

// refused drops the counts of the capped slots a claim was refused for when
// they all show room. Others are left: with every account full, dropping a
// count that says so, or one just being read, would have each request read
// again what the others are reading.
func (s *SharedSlots) refused(claim core.AccountClaim) {
	var refs []slotRef
	for _, spec := range claim.Slots {
		if spec.Limit <= 0 {
			continue
		}
		ref := slotRef{spec.Kind, claim.AccountID}
		if used, ok := s.counts.Peek(ref); !ok || used >= spec.Limit {
			return
		}
		refs = append(refs, ref)
	}
	s.counts.Invalidate(refs...)
}

// inUseBy reads with read the slots of kind in use of each of ids.
func inUseBy(ctx context.Context, read func(context.Context, []slotRef) ([]int, error), kind string, ids []int64) (map[int64]int, error) {
	refs := make([]slotRef, len(ids))
	for i, id := range ids {
		refs[i] = slotRef{kind, id}
	}
	counts, err := read(ctx, refs)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]int, len(ids))
	for i, id := range ids {
		out[id] = counts[i]
	}
	return out, nil
}

// SharedQueue is the AccountQueue whose list of waiting requests the node's
// concurrent readers share. The order is still the acquire script's.
type SharedQueue struct {
	*AccountQueue
	slots   *SharedSlots
	waiting *snapshot.Shared[struct{}, map[int64]int] // one value, the list
}

var _ core.PickQueue = (*SharedQueue)(nil)

// Shared is q for the gateway, which reads the counts of slots: those a
// refusal proves wrong are dropped.
func (q *AccountQueue) Shared(slots *SharedSlots) *SharedQueue {
	return &SharedQueue{AccountQueue: q, slots: slots,
		waiting: snapshot.NewShared(snapshot.LiveAge, func(ctx context.Context, _ []struct{}) ([]map[int64]int, error) {
			w, err := q.Waiting(ctx)
			return []map[int64]int{w}, err
		})}
}

// Acquire implements core.AccountQueue.
func (q *SharedQueue) Acquire(ctx context.Context, claim core.AccountClaim) (core.Admission, error) {
	adm, err := q.AccountQueue.Acquire(ctx, claim)
	if err != nil {
		return adm, err
	}
	if adm.Verdict == core.AdmissionFull {
		q.slots.refused(claim)
	}
	// It joined the queue or left it: the requests that pick an account to
	// queue for next must see it, or they would all pick the same one.
	if adm.Ticket != claim.Ticket {
		q.waiting.Invalidate(struct{}{})
	}
	return adm, nil
}

// Waiting implements core.AccountQueue: at most snapshot.LiveAge old. The
// map is shared: callers only read it.
func (q *SharedQueue) Waiting(ctx context.Context) (map[int64]int, error) {
	return theList(q.waiting.Get(ctx, []struct{}{{}}))
}

// WaitingNow implements core.PickQueue.
func (q *SharedQueue) WaitingNow(ctx context.Context) (map[int64]int, error) {
	return theList(q.waiting.Fresh(ctx, []struct{}{{}}))
}

// theList is the one value of a read of SharedQueue.waiting.
func theList(w []map[int64]int, err error) (map[int64]int, error) {
	if err != nil {
		return nil, err
	}
	return w[0], nil
}
