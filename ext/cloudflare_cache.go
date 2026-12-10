package ext

import "context"

// kept is one answer of the service, fetched on first use and kept until a
// step reports it retired.
type kept[T any] struct {
	// turn is held, as its one buffered slot, by whoever reads, fetches or
	// discards the answer. It is a channel rather than a mutex so that a caller
	// waiting for another one's fetch can give up when its context ends.
	turn chan struct{}
	// value is the answer: nil before the first fetch, after a failed one, and
	// after a discard.
	value *T
}

// newKept returns an empty slot.
func newKept[T any]() *kept[T] {
	return &kept[T]{turn: make(chan struct{}, 1)}
}

// get returns the kept answer, or the one fetch returns when there is none.
//
// The turn is held while fetch runs, so callers arriving meanwhile wait for its
// answer instead of paying for one of their own. A failed fetch keeps nothing,
// and the next caller fetches again. The pointer it returns names this answer
// to discard.
func (k *kept[T]) get(ctx context.Context, fetch func(context.Context) (T, error)) (*T, error) {
	select {
	case k.turn <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-k.turn }()
	if k.value != nil {
		return k.value, nil
	}
	value, err := fetch(ctx)
	if err != nil {
		return nil, err
	}
	k.value = &value
	return k.value, nil
}

// discard drops retired, which a step reported no longer supported, so the next
// get fetches a replacement.
//
// A replacement another run already fetched is kept, so runs that ran into the
// same retired answer together pay for one new one. When ctx ends first,
// nothing is dropped, and the next run to meet the retired answer drops it.
func (k *kept[T]) discard(ctx context.Context, retired *T) {
	select {
	case k.turn <- struct{}{}:
	case <-ctx.Done():
		return
	}
	if k.value == retired {
		k.value = nil
	}
	<-k.turn
}
