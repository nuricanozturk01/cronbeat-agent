// Package memory samples the memory use of Job pods from the metrics API.
package memory

import "sync"

const defaultMaxJobs = 5000

// Store keeps the highest memory use seen per container of a Job, and the
// memory limits. It is bounded: the oldest Job goes first.
type Store struct {
	mu      sync.Mutex
	jobs    map[string]*usage
	order   []string
	maxJobs int
}

type usage struct {
	peaks  map[string]int64
	limits map[string]int64
}

// NewStore creates a store with the default cap.
func NewStore() *Store { return newStore(defaultMaxJobs) }

func newStore(maxJobs int) *Store {
	return &Store{jobs: map[string]*usage{}, maxJobs: maxJobs}
}

func (s *Store) entry(namespace, job string) *usage {
	key := namespace + "/" + job
	if u := s.jobs[key]; u != nil {
		return u
	}
	u := &usage{peaks: map[string]int64{}, limits: map[string]int64{}}
	s.jobs[key] = u
	s.order = append(s.order, key)
	for len(s.order) > s.maxJobs {
		delete(s.jobs, s.order[0])
		s.order = s.order[1:]
	}
	return u
}

// SetLimits records the memory limits of the containers of a Job.
func (s *Store) SetLimits(namespace, job string, limits map[string]int64) {
	if len(limits) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.entry(namespace, job)
	for container, limit := range limits {
		u.limits[container] = limit
	}
}

// Observe records one sample.
func (s *Store) Observe(namespace, job, container string, bytes int64) {
	if bytes <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.entry(namespace, job)
	u.peaks[container] = max(u.peaks[container], bytes)
}

// Peak returns the peak of the container that came closest to its limit. When
// no container has a limit it is the highest peak and limit is nil.
func (s *Store) Peak(namespace, job string) (peak, limit *int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.jobs[namespace+"/"+job]
	if u == nil {
		return nil, nil
	}
	var bestRatio float64
	var bestPeak, bestLimit, highest int64
	for container, p := range u.peaks {
		highest = max(highest, p)
		if l := u.limits[container]; l > 0 && float64(p)/float64(l) > bestRatio {
			bestRatio, bestPeak, bestLimit = float64(p)/float64(l), p, l
		}
	}
	switch {
	case bestLimit > 0:
		return &bestPeak, &bestLimit
	case highest > 0:
		return &highest, nil
	}
	return nil, nil
}

// Forget drops a deleted Job.
func (s *Store) Forget(namespace, job string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := namespace + "/" + job
	if _, ok := s.jobs[key]; !ok {
		return
	}
	delete(s.jobs, key)
	for i, k := range s.order {
		if k == key {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
}
