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

package feed

import (
	"testing"
	"time"
)

func next(t *testing.T, ch <-chan int) int {
	t.Helper()
	select {
	case n, ok := <-ch:
		if !ok {
			t.Fatal("the channel closed")
		}
		return n
	case <-time.After(5 * time.Second):
		t.Fatal("nothing arrived")
	}
	return 0
}

// Every subscriber gets every notice, in order; a publisher never blocks on
// one that does not read; cancel closes the channel and may be called
// twice.
func TestFeedFansOutInOrder(t *testing.T) {
	f := Feed[int]{Resync: -1}
	a, cancelA := f.Subscribe()
	b, cancelB := f.Subscribe()
	for i := 1; i <= 3; i++ {
		f.Publish(i)
	}
	for _, ch := range []<-chan int{a, b} {
		for want := 1; want <= 3; want++ {
			if got := next(t, ch); got != want {
				t.Fatalf("got %d, want %d", got, want)
			}
		}
	}
	cancelA()
	cancelA()
	if _, ok := <-a; ok {
		t.Error("a cancelled subscription still delivers")
	}
	if f.Len() != 1 {
		t.Errorf("%d subscribers after one cancelled", f.Len())
	}
	cancelB()
}

// A subscriber that falls past the backlog, or is told some were missed,
// gets one Resync in place of what was queued, then what follows.
func TestFeedCollapsesIntoResync(t *testing.T) {
	f := Feed[int]{Resync: -1}
	ch, cancel := f.Subscribe()
	defer cancel()
	for i := 0; i < backlog+10; i++ {
		f.Publish(i)
	}
	// The first notices may be in flight already; past them comes the
	// resync, then nothing that was dropped.
	for {
		if n := next(t, ch); n == -1 {
			break
		}
	}
	f.Publish(7)
	if got := next(t, ch); got != 7 {
		t.Errorf("after the resync got %d, want 7", got)
	}
	f.PublishResync()
	if got := next(t, ch); got != -1 {
		t.Errorf("got %d, want the resync", got)
	}
}
