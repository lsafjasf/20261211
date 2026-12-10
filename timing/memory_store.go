package timing

import (
	"sync"
	"time"
)

type memoryClock interface {
	Now() time.Time
}

// MemoryStore is a process-local reference implementation. FileStore provides
// the same protocol across processes.
type MemoryStore struct {
	clock memoryClock

	mu        sync.Mutex
	nextToken uint64
	leases    map[string]Lease
	completed map[string]bool
}

func NewMemoryStore(clock memoryClock) *MemoryStore {
	return &MemoryStore{
		clock:     clock,
		nextToken: 1,
		leases:    make(map[string]Lease),
		completed: make(map[string]bool),
	}
}

func (s *MemoryStore) Now() time.Time { return s.clock.Now() }

func (s *MemoryStore) TryAcquire(task, owner string, ttl time.Duration) (Lease, bool, error) {
	if ttl <= 0 {
		return Lease{}, false, ErrInvalidTTL
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.completed[task] {
		return Lease{}, false, nil
	}
	now := s.clock.Now()
	if current, ok := s.leases[task]; ok && now.Before(current.ExpiresAt) {
		return Lease{}, false, nil
	}
	s.nextToken++
	lease := Lease{
		Task:      task,
		Owner:     owner,
		Token:     s.nextToken,
		ExpiresAt: now.Add(ttl),
	}
	s.leases[task] = lease
	return lease, true, nil
}

func (s *MemoryStore) Renew(lease Lease, ttl time.Duration) (Lease, bool, error) {
	if ttl <= 0 {
		return Lease{}, false, ErrInvalidTTL
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.leases[lease.Task]
	if !ok || current.Token != lease.Token || current.Owner != lease.Owner {
		return Lease{}, false, nil
	}
	now := s.clock.Now()
	if !current.ValidAt(now) {
		delete(s.leases, lease.Task)
		return Lease{}, false, nil
	}
	current.ExpiresAt = now.Add(ttl)
	s.leases[lease.Task] = current
	return current, true, nil
}

func (s *MemoryStore) Release(lease Lease) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.leases[lease.Task]
	if !ok || current.Token != lease.Token || current.Owner != lease.Owner {
		return false, nil
	}
	delete(s.leases, lease.Task)
	return true, nil
}

func (s *MemoryStore) Valid(lease Lease) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.leases[lease.Task]
	if !ok || current.Token != lease.Token || current.Owner != lease.Owner {
		return false, nil
	}
	return current.ValidAt(s.clock.Now()), nil
}

func (s *MemoryStore) Complete(task string, lease Lease) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.leases[task]
	if !ok || current.Token != lease.Token || current.Owner != lease.Owner {
		return false, nil
	}
	if !current.ValidAt(s.clock.Now()) {
		delete(s.leases, task)
		return false, nil
	}
	delete(s.leases, task)
	s.completed[task] = true
	return true, nil
}

func (s *MemoryStore) IsCompleted(task string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.completed[task], nil
}
