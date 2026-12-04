package collector

import (
	"context"
	"sync"

	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/slackapi"
)

// FakeRecordEmitter is an in-memory RecordEmitter test double. It records
// every record the collector emits, in order, and injects per-call errors
// so tests exercise emit-failure isolation (FR-013) and the zero-emission
// re-run (SC-002). The zero value is ready to use. It records what it
// receives and does not validate records — enforcing the raw-record
// contract is the real emitter's job, covered by its own tests.
type FakeRecordEmitter struct {
	mu sync.Mutex

	// Records holds every record passed to Emit whose call did not inject
	// an error, in emission order.
	Records []*rawrecord.MessageRecord

	// Errs is the per-call error sequence: entry i is returned by the
	// (i+1)-th Emit call instead of recording, and a nil entry records
	// normally. A non-empty sequence repeats its final entry once
	// exhausted, so a single entry fails every call and a trailing nil
	// entry recovers.
	Errs []error

	// calls counts every Emit invocation, including errored ones, so Errs
	// is indexed by call rather than by recorded record.
	calls int
}

// Emit records r and returns the injected error for the current call, if
// any.
func (f *FakeRecordEmitter) Emit(ctx context.Context, r *rawrecord.MessageRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls++
	if err := errorAt(f.Errs, f.calls-1); err != nil {
		return err
	}
	f.Records = append(f.Records, r)
	return nil
}

// FakeUserEmitter is an in-memory UserEmitter test double. It records
// every user snapshot the collector emits, in order, and injects per-call
// errors so tests exercise the emit-before-advance ordering of the user
// checkpoint (FR-015). The zero value is ready to use.
type FakeUserEmitter struct {
	mu sync.Mutex

	// Users holds every user passed to EmitUser whose call did not inject
	// an error, in emission order.
	Users []*slackapi.User

	// Errs is the per-call error sequence, with the same semantics as
	// FakeRecordEmitter.Errs.
	Errs []error

	// calls counts every EmitUser invocation, including errored ones, so
	// Errs is indexed by call rather than by recorded user.
	calls int
}

// EmitUser records u and returns the injected error for the current call,
// if any.
func (f *FakeUserEmitter) EmitUser(ctx context.Context, u *slackapi.User) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls++
	if err := errorAt(f.Errs, f.calls-1); err != nil {
		return err
	}
	f.Users = append(f.Users, u)
	return nil
}

// The assertions pin the fakes to the emitter interfaces in collector.go
// (contracts/collector.md): the doubles the contract tests drive must
// satisfy the surfaces the collector is typed against, so any drift
// between the two fails to compile here.
var (
	_ RecordEmitter = (*FakeRecordEmitter)(nil)
	_ UserEmitter   = (*FakeUserEmitter)(nil)
)
