package store

import "testing"

// adoptedLegacyMarkers are history versions the runner accepts as adoption
// markers of an older branch (see historyVersionError), never as steps.
var adoptedLegacyMarkers = map[int]bool{193: true, 194: true}

// futureMigrationVersion is the smallest version a newer release could
// record: above the latest step and not an adopted legacy marker. Once the
// sequence reached 192, "latest+1" became the legacy marker 193, which the
// runner rightly accepts, and the refusal tests silently tested nothing
// newer.
func futureMigrationVersion(steps []schemaMigration) int {
	v := latestMigration(steps) + 1
	for adoptedLegacyMarkers[v] {
		v++
	}
	return v
}

// A real step numbered like a legacy marker would be indistinguishable from
// the adopted history it stands for: the next migration after 192 is 195.
func TestSchemaMigrationsSkipAdoptedLegacyMarkers(t *testing.T) {
	for _, step := range schemaMigrations() {
		if adoptedLegacyMarkers[step.version] {
			t.Fatalf("migration %d reuses an adopted legacy marker; number it after 194", step.version)
		}
	}
	if v := futureMigrationVersion([]schemaMigration{{version: 192}}); v != 195 {
		t.Fatalf("future version after 192 = %d, want 195", v)
	}
	if v := futureMigrationVersion([]schemaMigration{{version: 200}}); v != 201 {
		t.Fatalf("future version after 200 = %d, want 201", v)
	}
}

// Parallel branches each pick the next free number, so two steps can land with
// the same version. The runner would then skip the second one on every
// database already past it, and on a fresh one the gateway fails at startup;
// neither shows up before a real gateway boots (met it with 209).
func TestSchemaMigrationsHaveUniqueIncreasingVersions(t *testing.T) {
	prev := 0
	for _, step := range schemaMigrations() {
		if step.version <= prev {
			t.Fatalf("migration %d follows %d: versions must be unique and increasing", step.version, prev)
		}
		prev = step.version
	}
}
