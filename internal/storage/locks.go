package storage

import (
	"context"
	"sync"
)

// UserLocks is an in-process per-user lock set. It implements Locker for
// single-instance use.
type UserLocks struct {
	m sync.Map // userID -> chan struct{} (capacity 1: holding a token = holding the lock)
}

// NewUserLocks returns an empty lock set.
func NewUserLocks() *UserLocks { return &UserLocks{} }

// Lock acquires the lock for userID, or gives up when ctx ends.
func (l *UserLocks) Lock(ctx context.Context, userID string) (func(), error) {
	if !ValidUserID(userID) {
		return nil, ErrInvalidUser
	}
	v, _ := l.m.LoadOrStore(userID, make(chan struct{}, 1))
	ch := v.(chan struct{})
	select {
	case ch <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-ch }) }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
