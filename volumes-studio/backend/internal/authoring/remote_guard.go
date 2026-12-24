package authoring

import (
	"sync/atomic"

	"aster/contracts/evolution"
)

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
// count has grown.
var remoteCallsUnderLock atomic.Int64

// A store function reaches a remote dependency through one of the accessors
// below and never through config directly. An accessor counts the call when
// the store lock is held, so the property "no remote call is made under the
// lock" is checked where the dependency is taken and does not depend on each
// caller remembering to note it.
//
// TryLock succeeding means the lock was free. TryLock failing means some
// goroutine holds it. The store functions that call out run on the request's
// goroutine, which is the one that would hold it, and Go's mutexes cannot be
// locked again by the goroutine that holds them. So a failure on a request's
// goroutine means the call is being made under the lock.
//
// What the guard does not see: a call made through config directly, without
// an accessor. TestRemoteDependenciesAreReachedOnlyThroughTheStore catches
// the one spelling s.config.<dependency>.<method>(; a dependency taken into
// a local first is not caught by either.

// authority returns the central authority for library access.
func (s *Store) authority() evolution.Authority {
	s.noteRemoteCall()
	return s.config.Authority
}

// evaluator returns the evaluation service.
func (s *Store) evaluator() Evaluator {
	s.noteRemoteCall()
	return s.config.Evaluator
}

// owners returns the service that records library ownership centrally.
func (s *Store) owners() LibraryOwners {
	s.noteRemoteCall()
	return s.config.Owners
}

// runArtifacts returns the service a run result's artifacts are fetched from.
func (s *Store) runArtifacts() RunResultArtifacts {
	s.noteRemoteCall()
	return s.config.RunArtifacts
}

// runResults returns the service that authorizes a run result.
func (s *Store) runResults() RunResultAuthority {
	s.noteRemoteCall()
	return s.config.RunResults
}

func (s *Store) noteRemoteCall() {
	if s.mu.TryLock() {
		s.mu.Unlock()
		return
	}
	remoteCallsUnderLock.Add(1)
}

// resetRemoteCallCount clears the count for a test and returns a function
// that reports how many remote calls were made under the lock since. The
// count is kept for the whole process, so a test that uses it drives one
// store at a time.
func (s *Store) resetRemoteCallCount() func() int64 {
	remoteCallsUnderLock.Store(0)
	return remoteCallsUnderLock.Load
}
