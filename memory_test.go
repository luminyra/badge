package badge_test

import (
	"testing"

	"github.com/luminyra/badge"
	"github.com/luminyra/badge/badgetest"
)

func TestMemory(t *testing.T) {
	badgetest.Run(t, badgetest.Harness{New: func(*testing.T) badge.Store { return &badge.Memory{} }, Rounds: 150})
}

// FuzzCompare looks for a seed whose random model and facts get another
// answer from badge than from the naive evaluator.
func FuzzCompare(f *testing.F) {
	f.Add(uint64(0))
	f.Fuzz(func(t *testing.T, seed uint64) {
		if !badgetest.Compare(t, &badge.Memory{}, "fuzz", seed) {
			t.Fail()
		}
	})
}
