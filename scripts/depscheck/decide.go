package main

import (
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

// forkLatest stands in for the latest version of a replace onto a different
// module path, which no version comparison can judge.
const forkLatest = "n/a (replaced by a different module)"

// finding is the verdict on one dependency.
type finding struct {
	Dep    dependency
	Latest string
	Behind bool
	// Untagged is set when the policy asks for a published release and the
	// line names a version above the highest one that is not published
	// itself, such as a pseudo-version of a later commit. It is not behind:
	// Latest would be a downgrade, so -bump never moves it.
	Untagged bool
	// Unused is set for a replace that applies to no module in the build list.
	Unused bool
	// Lookup is set when the latest version could not be looked up.
	Lookup *LookupError
	// Fresh is set when Latest was released less than freshWindow ago:
	// an undocumented lag behind it is reported, not failed.
	Fresh bool
	// Released is when Latest was released; zero when unknown.
	Released time.Time
	// Untouched is set, under -base, when the change leaves this line's
	// path and version as they were at the merge base: a lag behind latest
	// is then reported, not failed (ruling 640).
	Untouched bool
}

// freshWindow is how long a new release may go unadopted before a lag
// behind it, with no go.mod held: reason, fails the check.
const freshWindow = 7 * 24 * time.Hour

// assess judges one dependency against its `go list` entry. listed is false
// when the listing has no entry for the module at all.
//
// The latest version is, for a first-party module (path under firstParty),
// the highest published tag including -alpha prereleases, the version
// `make deps-latest` moves to (dependency-resolution.md §3). For a
// third-party require it is the go command's own Update answer, which
// prefers releases and skips retractions. A replace has no Update of its
// own, so for it the latest is the highest release in Versions.
//
// now is the clock the release age is measured against. Only the Update
// answer carries a release time; checkModule looks the missing one of a
// first-party tag up (needsReleaseTime).
func assess(dep dependency, mod listedModule, listed bool, firstParty string, now time.Time) finding {
	f := finding{Dep: dep}
	switch {
	case !listed:
		f.Lookup = &LookupError{Module: dep.Module, Reason: "go list returned no entry for it"}
		return f
	case mod.Error != nil:
		f.Lookup = &LookupError{Module: dep.Module, Reason: mod.Error.Err}
		return f
	case mod.Version == "" && dep.Kind == kindReplace:
		f.Unused = true
		return f
	case mod.Version == "":
		f.Lookup = &LookupError{Module: dep.Module, Reason: "not a known dependency"}
		return f
	case dep.Path != dep.Module:
		// A fork: holding it is always a decision that needs its reason.
		f.Latest, f.Behind = forkLatest, true
		return f
	}
	f.Latest = latestVersion(dep, mod, strings.HasPrefix(dep.Path, firstParty))
	f.Behind = isBehind(dep.Version, f.Latest)
	f.Untagged = isBehind(f.Latest, dep.Version) && !slices.Contains(mod.Versions, dep.Version)
	if f.Behind && mod.Update != nil && mod.Update.Version == f.Latest {
		f.release(mod.Update.Time, now)
	}
	return f
}

// release records when Latest was released and whether that is fresh at now.
func (f *finding) release(released, now time.Time) {
	f.Released, f.Fresh = released, isFresh(released, now)
}

// needsReleaseTime reports whether the seven-day decision on f waits for a
// look-up: a first-party module behind a tag Update gave no release time
// for, with no reason that settles it. The go command's Update skips
// prereleases, so it does not name most first-party tags.
func needsReleaseTime(f finding, firstParty string) bool {
	return f.Lookup == nil && f.Behind && f.Latest != forkLatest && f.Released.IsZero() &&
		f.Dep.Reason == "" && strings.HasPrefix(f.Dep.Path, firstParty)
}

// isFresh reports whether a release at released is younger than
// freshWindow at now. An unknown (zero) release time is never fresh.
func isFresh(released, now time.Time) bool {
	if released.IsZero() {
		return false
	}
	return now.Sub(released) < freshWindow
}

func latestVersion(dep dependency, mod listedModule, firstParty bool) string {
	if dep.Kind == kindRequire && !firstParty {
		if mod.Update != nil {
			return mod.Update.Version
		}
		return dep.Version
	}
	candidates := mod.Versions
	if !firstParty {
		if releases := releasesOnly(mod.Versions); len(releases) > 0 {
			candidates = releases
		}
	}
	if len(candidates) > 0 {
		return slices.MaxFunc(candidates, semver.Compare)
	}
	if mod.Update != nil {
		return mod.Update.Version
	}
	return dep.Version
}

// isBehind reports whether current is a lower semantic version than latest.
// A pseudo-version sorts above the tag it follows, so it is behind only a
// later tag.
func isBehind(current, latest string) bool {
	return semver.Compare(current, latest) < 0
}

func releasesOnly(versions []string) []string {
	var releases []string
	for _, v := range versions {
		if !isPrerelease(v) {
			releases = append(releases, v)
		}
	}
	return releases
}

// isPrerelease reports a semantic-version prerelease, including a
// pseudo-version.
func isPrerelease(version string) bool {
	return semver.Prerelease(version) != ""
}
