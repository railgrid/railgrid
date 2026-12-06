/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package feed fans change notices out to every subscriber in a process:
// what a store's Watch call hands out (the assistant store's turn changes,
// the agents store's webhook deliveries). A publisher never blocks: each
// subscriber has its own queue, drained into its channel by its own
// goroutine, and a queue that overflows collapses into the feed's Resync
// notice, which costs the reader a full re-read and never a change.
package feed

import "sync"

// backlog bounds what one subscriber may fall behind by.
const backlog = 4096

// Feed is the fan-out. Resync is the notice that says "changes were
// missed"; a zero Feed with Resync set is ready to use.
type Feed[T any] struct {
	Resync T

	mu   sync.Mutex
	subs map[*sub[T]]struct{}
}

type sub[T any] struct {
	mu     sync.Mutex
	queue  []T
	resync bool
	wake   chan struct{}
	done   chan struct{}
	out    chan T
}

// Subscribe adds a subscriber. cancel removes it and closes its channel; it
// may be called more than once.
func (f *Feed[T]) Subscribe() (<-chan T, func()) {
	s := &sub[T]{wake: make(chan struct{}, 1), done: make(chan struct{}), out: make(chan T)}
	f.mu.Lock()
	if f.subs == nil {
		f.subs = map[*sub[T]]struct{}{}
	}
	f.subs[s] = struct{}{}
	f.mu.Unlock()
	go s.run(f.Resync)

	var once sync.Once
	return s.out, func() {
		once.Do(func() {
			f.mu.Lock()
			delete(f.subs, s)
			f.mu.Unlock()
			close(s.done)
		})
	}
}

// Publish queues a notice for every subscriber.
func (f *Feed[T]) Publish(notice T) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for s := range f.subs {
		s.push(notice, false)
	}
}

// PublishResync tells every subscriber that notices may have been missed.
func (f *Feed[T]) PublishResync() {
	f.mu.Lock()
	defer f.mu.Unlock()
	var zero T
	for s := range f.subs {
		s.push(zero, true)
	}
}

// Len is the number of subscribers.
func (f *Feed[T]) Len() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.subs)
}

func (s *sub[T]) push(notice T, resync bool) {
	s.mu.Lock()
	switch {
	case resync || s.resync || len(s.queue) >= backlog:
		// A pending resync covers every notice queued before it.
		s.queue, s.resync = nil, true
	default:
		s.queue = append(s.queue, notice)
	}
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *sub[T]) run(resync T) {
	defer close(s.out)
	for {
		select {
		case <-s.done:
			return
		case <-s.wake:
		}
		for {
			next, ok := s.pop(resync)
			if !ok {
				break
			}
			select {
			case s.out <- next:
			case <-s.done:
				return
			}
		}
	}
}

// pop takes the next notice to hand out: a pending resync first.
func (s *sub[T]) pop(resync T) (T, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.resync:
		s.resync = false
		return resync, true
	case len(s.queue) > 0:
		next := s.queue[0]
		s.queue = s.queue[1:]
		return next, true
	}
	var zero T
	return zero, false
}
