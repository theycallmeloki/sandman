package index

import (
	"sync"
	"time"
)

// rwMutex is a reader/writer lock whose acquisitions can be bounded by a
// caller deadline. Slow index rebuilds hold the write lock for their full
// duration; a concurrent listing with a deadline must be able to give up
// instead of waiting for the rebuild to finish.
type rwMutex struct {
	mu             sync.Mutex
	readers        int
	writer         bool
	waitingWriters int
	wait           chan struct{}
}

func (l *rwMutex) notifyLocked() {
	if l.wait != nil {
		close(l.wait)
		l.wait = nil
	}
}

func (l *rwMutex) waitChLocked() <-chan struct{} {
	if l.wait == nil {
		l.wait = make(chan struct{})
	}
	return l.wait
}

func waitLock(ch <-chan struct{}, deadline time.Time) error {
	if deadline.IsZero() {
		<-ch
		return nil
	}
	d := time.Until(deadline)
	if d <= 0 {
		return ErrDeadlineExceeded
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ch:
		return nil
	case <-timer.C:
		return ErrDeadlineExceeded
	}
}

func (l *rwMutex) RLock() { _ = l.rlock(time.Time{}) }

func (l *rwMutex) RLockWithin(deadline time.Time) error { return l.rlock(deadline) }

func (l *rwMutex) rlock(deadline time.Time) error {
	l.mu.Lock()
	for l.writer || l.waitingWriters > 0 {
		ch := l.waitChLocked()
		l.mu.Unlock()
		if err := waitLock(ch, deadline); err != nil {
			return err
		}
		l.mu.Lock()
	}
	l.readers++
	l.mu.Unlock()
	return nil
}

func (l *rwMutex) RUnlock() {
	l.mu.Lock()
	l.readers--
	if l.readers < 0 {
		l.mu.Unlock()
		panic("index: RUnlock of unlocked rwMutex")
	}
	if l.readers == 0 {
		l.notifyLocked()
	}
	l.mu.Unlock()
}

func (l *rwMutex) Lock() { _ = l.lock(time.Time{}) }

func (l *rwMutex) LockWithin(deadline time.Time) error { return l.lock(deadline) }

func (l *rwMutex) lock(deadline time.Time) error {
	l.mu.Lock()
	if !l.writer && l.readers == 0 && l.waitingWriters == 0 {
		l.writer = true
		l.mu.Unlock()
		return nil
	}
	l.waitingWriters++
	for {
		ch := l.waitChLocked()
		l.mu.Unlock()
		if err := waitLock(ch, deadline); err != nil {
			l.mu.Lock()
			l.waitingWriters--
			if l.waitingWriters == 0 {
				l.notifyLocked()
			}
			l.mu.Unlock()
			return err
		}
		l.mu.Lock()
		if !l.writer && l.readers == 0 {
			l.writer = true
			l.waitingWriters--
			l.mu.Unlock()
			return nil
		}
	}
}

func (l *rwMutex) Unlock() {
	l.mu.Lock()
	if !l.writer {
		l.mu.Unlock()
		panic("index: Unlock of unlocked rwMutex")
	}
	l.writer = false
	l.notifyLocked()
	l.mu.Unlock()
}
