package ext

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// countedFetch answers with value and counts its runs, after waiting for
// release when it is not nil.
func countedFetch(runs *atomic.Int32, value string, release <-chan struct{}) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		runs.Add(1)
		if release != nil {
			<-release
		}
		return value, nil
	}
}

func TestConcurrentFirstCallersShareOneFetch(t *testing.T) {
	slot := newKept[string]()
	var runs atomic.Int32
	release := make(chan struct{})

	results := make([]*string, 2)
	var wait sync.WaitGroup
	for index := range results {
		wait.Go(func() {
			value, err := slot.get(t.Context(), countedFetch(&runs, "v1", release))
			if err != nil {
				t.Errorf("caller %d: %v", index, err)
			}
			results[index] = value
		})
	}
	// Let both callers reach the slot before the fetch answers.
	time.Sleep(50 * time.Millisecond)
	close(release)
	wait.Wait()

	if runs.Load() != 1 {
		t.Errorf("want one fetch, got %d", runs.Load())
	}
	if results[0] == nil || results[0] != results[1] || *results[0] != "v1" {
		t.Errorf("both callers must get the same answer, got %v and %v", results[0], results[1])
	}
}

func TestAFailedFetchKeepsNothing(t *testing.T) {
	slot := newKept[string]()
	failure := errors.New("the service is down")
	if _, err := slot.get(t.Context(), func(context.Context) (string, error) { return "", failure }); !errors.Is(err, failure) {
		t.Fatalf("want the fetch error, got %v", err)
	}
	var runs atomic.Int32
	value, err := slot.get(t.Context(), countedFetch(&runs, "v1", nil))
	if err != nil || *value != "v1" || runs.Load() != 1 {
		t.Errorf("the next caller must fetch again, got %v, %v after %d fetches", value, err, runs.Load())
	}
}

func TestADiscardedAnswerIsFetchedAgainOnce(t *testing.T) {
	slot := newKept[string]()
	var runs atomic.Int32
	retired, err := slot.get(t.Context(), countedFetch(&runs, "v1", nil))
	if err != nil {
		t.Fatal(err)
	}

	slot.discard(t.Context(), retired)
	replacement, err := slot.get(t.Context(), countedFetch(&runs, "v2", nil))
	if err != nil {
		t.Fatal(err)
	}
	// A second run that met the retired answer too keeps the replacement.
	slot.discard(t.Context(), retired)
	later, err := slot.get(t.Context(), countedFetch(&runs, "v3", nil))
	if err != nil {
		t.Fatal(err)
	}
	if *replacement != "v2" || later != replacement || runs.Load() != 2 {
		t.Errorf("got %q then %q after %d fetches", *replacement, *later, runs.Load())
	}
}

func TestAWaitingCallerGivesUpWhenItsContextEnds(t *testing.T) {
	slot := newKept[string]()
	var runs atomic.Int32
	release := make(chan struct{})
	defer close(release)
	go func() { _, _ = slot.get(context.Background(), countedFetch(&runs, "v1", release)) }()
	for runs.Load() == 0 {
		time.Sleep(time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := slot.get(ctx, countedFetch(&runs, "v2", nil)); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("want the context's error while another fetch runs, got %v", err)
	}
	// Dropping an answer gives up the same way, and drops nothing.
	slot.discard(ctx, nil)
}
