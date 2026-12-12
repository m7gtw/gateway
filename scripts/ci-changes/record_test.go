package main

import "testing"

func TestRecordedReleaseScopeIsStrictAndVersionIndependent(t *testing.T) {
	for _, version := range []string{"0-1-6", "12-34-105"} {
		blog := "site/landing/src/content/blog/en/"
		paths := []string{"RELEASED.md", "scripts/release-content-baseline.json", blog + "feature-a.md", blog + "m7gtw-" + version + ".md"}
		if !recordPaths(paths) {
			t.Fatal("valid record not recognized", version)
		}
		if g, j := codeQL(paths); g || j {
			t.Fatal("record contains no Go or JS")
		}
		for _, bad := range [][]string{paths[1:], paths[:3], append(append([]string{}, paths...), blog+"unexpected.mdx"), append(append([]string{}, paths...), "scripts/release-content-other.json")} {
			if recordPaths(bad) {
				t.Fatal("broad record profile", bad)
			}
		}
	}
}
