package store

import (
	"crypto/rand"
	"encoding/binary"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Stateful property tests run seeded random sequences of operations against
// the store and compare every step with a model of their own. Each test
// lists the seeds every gate runs; a seed that once failed stays in that
// list as the regression of its defect. Two overrides explore further:
//
//	go test ./internal/store -run TestName -property.seeds=7,99   # these seeds instead
//	go test ./internal/store -run TestName -property.explore=50   # the listed seeds and 50 new ones
//
// GATEWAY_TEST_PROPERTY_SEEDS and GATEWAY_TEST_PROPERTY_EXPLORE do the same
// for runners that cannot pass test flags. Every seed runs as its own
// subtest, "seed=N", on its own database, so a failing seed reruns alone.
var (
	propertySeedsFlag   = flag.String("property.seeds", "", "comma-separated seeds the stateful property tests run instead of their fixed lists")
	propertyExploreFlag = flag.String("property.explore", "", "how many new random seeds the stateful property tests run beside their fixed lists")
)

// propertyExploreMax bounds an exploration run.
const propertyExploreMax = 10_000

// propertySeeds is the seeds a property test runs (parsePropertySeeds) from
// the flags, or else the environment.
func propertySeeds(t *testing.T, fixed []uint64) ([]uint64, bool) {
	t.Helper()
	seeds, onlyFixed, err := parsePropertySeeds(fixed, firstSet(*propertySeedsFlag, os.Getenv("GATEWAY_TEST_PROPERTY_SEEDS")), firstSet(*propertyExploreFlag, os.Getenv("GATEWAY_TEST_PROPERTY_EXPLORE")))
	if err != nil {
		t.Fatal(err)
	}
	if !onlyFixed {
		t.Logf("property seeds: %v", seeds)
	}
	return seeds, onlyFixed
}

// parsePropertySeeds is the listed seeds when a list is given, otherwise the
// fixed ones, plus explore new random seeds, and whether that is exactly the
// fixed list. A malformed value is an error; it never falls back to the
// fixed list.
func parsePropertySeeds(fixed []uint64, listed, explore string) (seeds []uint64, onlyFixed bool, err error) {
	seeds = append(seeds, fixed...)
	if listed != "" {
		seeds = nil
		for _, field := range strings.Split(listed, ",") {
			seed, err := strconv.ParseUint(strings.TrimSpace(field), 10, 64)
			if err != nil {
				return nil, false, fmt.Errorf("property seeds %q: %w", listed, err)
			}
			seeds = append(seeds, seed)
		}
	}
	if explore != "" {
		n, err := strconv.Atoi(explore)
		if err != nil || n < 1 || n > propertyExploreMax {
			return nil, false, fmt.Errorf("property exploration %q: a count from 1 to %d", explore, propertyExploreMax)
		}
		var raw [8]byte
		for range n {
			if _, err = rand.Read(raw[:]); err != nil {
				return nil, false, err
			}
			seeds = append(seeds, binary.LittleEndian.Uint64(raw[:]))
		}
	}
	if len(seeds) == 0 {
		return nil, false, fmt.Errorf("no property seeds to run")
	}
	return seeds, listed == "" && explore == "", nil
}

func firstSet(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// runPropertySeeds runs one seeded sequence per seed. A failure names its
// seed and the command that reruns it alone. It reports whether exactly the
// fixed seeds ran, every one of them (no override and no -run filter), so
// a test can hold the fixed list to a coverage floor.
func runPropertySeeds(t *testing.T, fixed []uint64, run func(t *testing.T, seed uint64)) bool {
	t.Helper()
	seeds, onlyFixed := propertySeeds(t, fixed)
	// Only a seed that ran to the end counts: without a database every seed
	// skips, and a coverage floor over nothing would fail for no reason.
	completed := 0
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Cleanup(func() {
				if !t.Skipped() {
					completed++
				}
				if t.Failed() {
					t.Logf("seed %d failed; rerun it alone with: go test ./internal/store -count=1 -run '^%s$' -property.seeds=%d, and add it to the test's fixed seeds with the fix", seed, strings.SplitN(t.Name(), "/", 2)[0], seed)
				}
			})
			run(t, seed)
		})
	}
	return onlyFixed && completed == len(seeds)
}

// propertyTrail keeps the last operations of a sequence, so a failure shows
// how the state was reached.
type propertyTrail struct {
	steps []string
}

const propertyTrailKept = 1000

func (p *propertyTrail) add(format string, args ...any) {
	p.steps = append(p.steps, fmt.Sprintf(format, args...))
	if len(p.steps) > propertyTrailKept {
		p.steps = p.steps[len(p.steps)-propertyTrailKept:]
	}
}

func (p *propertyTrail) String() string {
	return "last operations:\n  " + strings.Join(p.steps, "\n  ")
}

// The seed overrides: the fixed list by default, a list instead of it,
// explored seeds beside it, and every malformed value refused.
func TestPropertySeedOverrides(t *testing.T) {
	fixed := []uint64{1, 2}
	if seeds, only, err := parsePropertySeeds(fixed, "", ""); err != nil || !only || !slices.Equal(seeds, fixed) {
		t.Fatal("the fixed list:", seeds, only, err)
	}
	if seeds, only, err := parsePropertySeeds(fixed, "7, 18446744073709551615", ""); err != nil || only || !slices.Equal(seeds, []uint64{7, 18446744073709551615}) {
		t.Fatal("a listed override:", seeds, only, err)
	}
	if seeds, only, err := parsePropertySeeds(fixed, "", "3"); err != nil || only || len(seeds) != 5 || !slices.Equal(seeds[:2], fixed) {
		t.Fatal("explored seeds:", seeds, only, err)
	}
	for _, bad := range [][2]string{{"7,", ""}, {"x", ""}, {"-1", ""}, {"", "0"}, {"", "10001"}, {"", "many"}} {
		if seeds, _, err := parsePropertySeeds(fixed, bad[0], bad[1]); err == nil {
			t.Fatalf("%q accepted: %v", bad, seeds)
		}
	}
	if _, _, err := parsePropertySeeds(nil, "", ""); err == nil {
		t.Fatal("no seeds at all accepted")
	}
}
