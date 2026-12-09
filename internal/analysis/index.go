package analysis

import (
	"slices"
	"sync"

	"g5d.dev/fotomi/internal/ml"
)

// index does brute-force nearest neighbour search, partitioned by owner.
type index struct {
	mu     sync.RWMutex
	owners map[string]*ownerIndex
	byID   map[string]string
}

type ownerIndex struct {
	ids  []string
	vecs [][]float32
	pos  map[string]int
}

type Match struct {
	ID       string
	Distance float32
}

func newIndex() *index {
	return &index{owners: map[string]*ownerIndex{}, byID: map[string]string{}}
}

func (x *index) add(owner, id string, vec []float32) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if prev, ok := x.byID[id]; ok && prev != owner {
		x.removeLocked(id)
	}
	o := x.owners[owner]
	if o == nil {
		o = &ownerIndex{pos: map[string]int{}}
		x.owners[owner] = o
	}
	if i, ok := o.pos[id]; ok {
		o.vecs[i] = vec
		return
	}
	o.pos[id] = len(o.ids)
	o.ids = append(o.ids, id)
	o.vecs = append(o.vecs, vec)
	x.byID[id] = owner
}

func (x *index) remove(ids ...string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, id := range ids {
		x.removeLocked(id)
	}
}

func (x *index) removeLocked(id string) {
	owner, ok := x.byID[id]
	if !ok {
		return
	}
	delete(x.byID, id)
	o := x.owners[owner]
	i := o.pos[id]
	last := len(o.ids) - 1
	o.ids[i], o.vecs[i] = o.ids[last], o.vecs[last]
	o.pos[o.ids[i]] = i
	o.ids, o.vecs = o.ids[:last], o.vecs[:last]
	delete(o.pos, id)
}

func (x *index) get(id string) []float32 {
	x.mu.RLock()
	defer x.mu.RUnlock()
	o := x.owners[x.byID[id]]
	if o == nil {
		return nil
	}
	return o.vecs[o.pos[id]]
}

// A maxDistance <= 0 returns every entry.
func (x *index) search(owner string, vec []float32, maxDistance float32) []Match {
	x.mu.RLock()
	defer x.mu.RUnlock()
	o := x.owners[owner]
	if o == nil {
		return nil
	}
	var matches []Match
	for i, v := range o.vecs {
		d := ml.Distance(vec, v)
		if maxDistance <= 0 || d <= maxDistance {
			matches = append(matches, Match{ID: o.ids[i], Distance: d})
		}
	}
	slices.SortFunc(matches, func(a, b Match) int {
		switch {
		case a.Distance < b.Distance:
			return -1
		case a.Distance > b.Distance:
			return 1
		}
		return 0
	})
	return matches
}

type hashIndex struct {
	mu     sync.RWMutex
	owners map[string]map[string]uint64
	byID   map[string]string
}

func newHashIndex() *hashIndex {
	return &hashIndex{owners: map[string]map[string]uint64{}, byID: map[string]string{}}
}

func (x *hashIndex) add(owner, id string, hash uint64) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if prev, ok := x.byID[id]; ok && prev != owner {
		delete(x.owners[prev], id)
	}
	if x.owners[owner] == nil {
		x.owners[owner] = map[string]uint64{}
	}
	x.owners[owner][id] = hash
	x.byID[id] = owner
}

func (x *hashIndex) remove(ids ...string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, id := range ids {
		if owner, ok := x.byID[id]; ok {
			delete(x.owners[owner], id)
			delete(x.byID, id)
		}
	}
}

func (x *hashIndex) get(id string) (uint64, bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	h, ok := x.owners[x.byID[id]][id]
	return h, ok
}

func (x *hashIndex) search(owner string, hash uint64, maxBits int) []string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	var ids []string
	for id, h := range x.owners[owner] {
		if ml.HashDistance(hash, h) <= maxBits {
			ids = append(ids, id)
		}
	}
	return ids
}
