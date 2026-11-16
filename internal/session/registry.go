package session

import "sync"

const shardCount = 64

type registry struct {
	shards [shardCount]registryShard
}

type registryShard struct {
	mu sync.RWMutex
	m  map[string]*Actor
}

func newRegistry() *registry {
	r := &registry{}
	for i := range r.shards {
		r.shards[i].m = make(map[string]*Actor)
	}
	return r
}

func shardFor(id string) int {
	var h uint32 = 2166136261
	for i := 0; i < len(id); i++ {
		h ^= uint32(id[i])
		h *= 16777619
	}
	return int(h % shardCount)
}

func (r *registry) add(a *Actor) {
	s := &r.shards[shardFor(a.id)]
	s.mu.Lock()
	s.m[a.id] = a
	s.mu.Unlock()
}

func (r *registry) get(id string) (*Actor, bool) {
	s := &r.shards[shardFor(id)]
	s.mu.RLock()
	a, ok := s.m[id]
	s.mu.RUnlock()
	return a, ok
}

func (r *registry) remove(id string) {
	s := &r.shards[shardFor(id)]
	s.mu.Lock()
	delete(s.m, id)
	s.mu.Unlock()
}

func (r *registry) snapshot() []*Actor {
	var out []*Actor
	for i := range r.shards {
		s := &r.shards[i]
		s.mu.RLock()
		for _, a := range s.m {
			out = append(out, a)
		}
		s.mu.RUnlock()
	}
	return out
}

func (r *registry) len() int {
	n := 0
	for i := range r.shards {
		s := &r.shards[i]
		s.mu.RLock()
		n += len(s.m)
		s.mu.RUnlock()
	}
	return n
}
