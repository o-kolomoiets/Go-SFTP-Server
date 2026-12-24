// SPDX-License-Identifier: Apache-2.0

package fault

import (
	"slices"
	"testing"
)

func TestFault(t *testing.T) {
	panics := func(n int64) (yes bool) {
		defer func() { yes = recover() != nil }()
		P(n)
		return false
	}
	Arm(2)
	if panics(1) {
		t.Error("place 1 panics, and 2 is armed")
	}
	if Disarm() {
		t.Error("something has panicked before place 2 was reached")
	}
	if panics(2) {
		t.Error("place 2 panics although it is disarmed")
	}
	Arm(2)
	if !panics(2) || panics(2) {
		t.Error("place 2 has to panic, and only once")
	}
	if !Disarm() {
		t.Error("nothing has panicked, says Disarm")
	}
	for range 2 {
		if got := Record(func() { P(7); P(3); P(7) }); !slices.Equal(got, []int64{3, 7}) {
			t.Errorf("Record: %v, want 3 and 7", got)
		}
	}
	P(4)
	if got := Record(func() {}); len(got) != 0 {
		t.Errorf("Record has %v from before", got)
	}
}

func TestResult(t *testing.T) {
	var r Result
	r.Add(Breaks) // nothing to tell
	if r.Harm != None {
		t.Errorf("no details, and it %v", r.Harm)
	}
	r.Add(Leaves, "a file")
	r.Add(Crashes, "a crash")
	r.Add(Unreported, "no report", "no event")
	if r.Harm != Crashes || !slices.Equal(r.Details, []string{"a file", "a crash", "no report", "no event"}) {
		t.Errorf("%v %q", r.Harm, r.Details)
	}
}
