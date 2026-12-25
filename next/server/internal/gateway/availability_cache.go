package gateway

import (
	"sync"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"google.golang.org/protobuf/proto"
)

const (
	// availabilityCacheTTL bounds how long a node reuses a positive
	// ModelAvailability_AVAILABLE answer in multi-account pool checks for an
	// unchanged quota snapshot (Revision, Generation).
	availabilityCacheTTL = 200 * time.Millisecond
	// availabilityCacheMaxEntries caps the node-level availability cache.
	availabilityCacheMaxEntries = 16384
)

type availabilityCacheKey struct {
	pluginKey       string
	accountID       int64
	accountType     string
	model           string
	clientModel     string
	quotaPresent    bool
	quotaRevision   int64
	quotaGeneration int64
}

func makeAvailabilityCacheKey(pluginKey string, c *pluginv1.ModelAvailabilityCandidate, q *pluginv1.AccountQuotaSnapshot) availabilityCacheKey {
	return availabilityCacheKey{
		pluginKey:       pluginKey,
		accountID:       c.AccountId,
		accountType:     c.AccountType,
		model:           c.Model,
		clientModel:     c.ClientModel,
		quotaPresent:    q != nil,
		quotaRevision:   q.GetRevision(),
		quotaGeneration: q.GetGeneration(),
	}
}

// availabilityCache caches positive ModelAvailability_AVAILABLE verdicts across
// concurrent multi-account prechecks on one node. The zero value is ready.
type availabilityCache struct {
	mu      sync.RWMutex
	entries map[availabilityCacheKey]time.Time
}

func (c *availabilityCache) get(k availabilityCacheKey, now time.Time) bool {
	c.mu.RLock()
	exp, ok := c.entries[k]
	c.mu.RUnlock()
	return ok && now.Before(exp)
}

func (c *availabilityCache) deleteKeys(keys []availabilityCacheKey) {
	if len(keys) == 0 {
		return
	}
	c.mu.Lock()
	for _, k := range keys {
		delete(c.entries, k)
	}
	c.mu.Unlock()
}

func (c *availabilityCache) putMany(keys []availabilityCacheKey, now time.Time) {
	if len(keys) == 0 {
		return
	}
	exp := now.Add(availabilityCacheTTL)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[availabilityCacheKey]time.Time, min(len(keys), availabilityCacheMaxEntries))
	}
	if len(c.entries)+len(keys) > availabilityCacheMaxEntries {
		for k, until := range c.entries {
			if !now.Before(until) {
				delete(c.entries, k)
			}
		}
		if len(c.entries)+len(keys) > availabilityCacheMaxEntries {
			clear(c.entries)
		}
	}
	for _, k := range keys {
		if len(c.entries) >= availabilityCacheMaxEntries {
			break
		}
		c.entries[k] = exp
	}
}

// filterCandidates splits the candidates of refs into cache misses that must be
// asked live and unexpired cache hits, cloning quota snapshots onto unasked
// candidates only.
func (c *availabilityCache) filterCandidates(
	plugin string,
	refs []core.AccountRef,
	candidates map[int64][]*pluginv1.ModelAvailabilityCandidate,
	read *quotaRead,
	canCache bool,
	now time.Time,
) (unasked []*pluginv1.ModelAvailabilityCandidate, hit map[availabilityKey]*pluginv1.ModelAvailability, cachedAccounts map[int64]bool) {
	for i := range refs {
		ref := &refs[i]
		q := read.snapshots[ref.ID]
		fresh := canCache && !read.missing[ref.ID] && !read.stale[ref.ID]
		for _, cand := range candidates[ref.ID] {
			if fresh && c.get(makeAvailabilityCacheKey(plugin, cand, q), now) {
				if hit == nil {
					hit = make(map[availabilityKey]*pluginv1.ModelAvailability, len(refs))
					cachedAccounts = make(map[int64]bool, len(refs))
				}
				hit[availabilityKey{ref.ID, cand.Model}] = &pluginv1.ModelAvailability{
					AccountId: ref.ID,
					Model:     cand.Model,
					State:     pluginv1.ModelAvailability_AVAILABLE,
				}
				cachedAccounts[ref.ID] = true
				continue
			}
			if q != nil {
				cand.Quota = proto.Clone(q).(*pluginv1.AccountQuotaSnapshot)
			}
			unasked = append(unasked, cand)
		}
	}
	return unasked, hit, cachedAccounts
}

// recordLiveResults evicts any candidate whose live check failed or returned a
// non-AVAILABLE state (from single-account guards as well as pool checks), and
// caches fresh positive AVAILABLE answers of clean multi-account checks.
func (c *availabilityCache) recordLiveResults(
	plugin string,
	askedCandidates []*pluginv1.ModelAvailabilityCandidate,
	asked map[availabilityKey]*pluginv1.ModelAvailability,
	read *quotaRead,
	failure availabilityCallFailure,
	storePositive bool,
	now time.Time,
) {
	var toEvict, toStore []availabilityCacheKey
	for _, cand := range askedCandidates {
		q := read.snapshots[cand.AccountId]
		res := asked[availabilityKey{cand.AccountId, cand.Model}]
		if failure.code != "" || res == nil || res.State != pluginv1.ModelAvailability_AVAILABLE {
			toEvict = append(toEvict, makeAvailabilityCacheKey(plugin, cand, q))
			continue
		}
		if storePositive && !read.missing[cand.AccountId] && !read.stale[cand.AccountId] {
			toStore = append(toStore, makeAvailabilityCacheKey(plugin, cand, q))
		}
	}
	c.deleteKeys(toEvict)
	if storePositive && failure.code == "" {
		c.putMany(toStore, now)
	}
}
