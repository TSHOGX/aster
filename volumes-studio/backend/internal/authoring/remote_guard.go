package authoring

import "sync/atomic"

// remoteCallsUnderLock counts the remote dependency calls made while the store
// lock was held, across every store in the process.
//
// The store lock serializes every write and, through the single database
// connection, most reads. A remote call made while it is held keeps it for as
// long as the remote service takes to answer, so one slow identity or artifact
// service stalls every other Studio request, file downloads included.
//
// The count is a test oracle, not a runtime control: nothing in service reads
// it. A test resets it, drives the paths it cares about, and fails if the
// count has grown. guardedRemoteCalls lists the store functions that call a
// remote dependency, so a call added outside them fails its own test.
var remoteCallsUnderLock atomic.Int64

// noteRemoteCall records that a store function is about to call a remote
// dependency. Every store function that calls one calls this first.
//
// TryLock failing means some goroutine holds the lock. The store functions
// that call out run on the request's goroutine, which is the one that would
// hold it, so a failure there means the call is about to be made under the
// lock. When it succeeds the lock was free and is released again at once.
func (s *Store) noteRemoteCall() {
	if s.mu.TryLock() {
		s.mu.Unlock()
		return
	}
	remoteCallsUnderLock.Add(1)
}

// resetRemoteCallCount clears the count for a test and returns a function
// that reports how many remote calls were made under the lock since.
func (s *Store) resetRemoteCallCount() func() int64 {
	remoteCallsUnderLock.Store(0)
	return remoteCallsUnderLock.Load
}
