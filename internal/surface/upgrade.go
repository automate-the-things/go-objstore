// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed:
//
// 1. GNU Affero General Public License v3.0 (AGPL-3.0)
//    See LICENSE file or visit https://www.gnu.org/licenses/agpl-3.0.html
//
// 2. Commercial License
//    Contact licensing@automatethethings.com for commercial licensing options.

package surface

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	// UpgradeDir holds one data directory for each release, named by its
	// version. TestConformanceUpgrade in api/sdks/go serves each of them with
	// the current server.
	UpgradeDir = "api/surface/upgrade"

	// restoreSubject starts the subject of the commit that the release target
	// makes after the tags: it puts the in-repo replaces back into the go.mod
	// files of the nested modules. See RELEASE_CUT in
	// mk/template/release-common.mk.
	restoreSubject = "chore(release): restore in-repo replaces after v"
)

// storedDirs hold the stored objects that an earlier release wrote, each with
// the README that names the release. The golden tests of their packages read
// them.
var storedDirs = []string{
	"pkg/common/testdata/golden",
	"pkg/replication/testdata/golden",
	"backup/pkg/repo/testdata/golden",
}

// upgradeFiles are the files that every complete data directory holds: the
// objects of upgradeObjects in api/sdks/go/conformance_test.go, each with its
// metadata, and the replication policy. The files that a release wrote beside
// them are in releaseFiles in upgrade_test.go.
var upgradeFiles = []string{
	".replication-policies.json",
	"upgrade/by/grpc",
	"upgrade/by/grpc.metadata.json",
	"upgrade/by/mcp",
	"upgrade/by/mcp.metadata.json",
	"upgrade/by/quic",
	"upgrade/by/quic.metadata.json",
	"upgrade/by/rest",
	"upgrade/by/rest.metadata.json",
	"upgrade/by/unix",
	"upgrade/by/unix.metadata.json",
	"upgrade/empty",
	"upgrade/empty.metadata.json",
	"upgrade/nested/deeply/object.txt",
	"upgrade/nested/deeply/object.txt.metadata.json",
}

// errIncomplete refuses a data directory without all of its files. Under the
// freeze the missing ones could not be added later.
var errIncomplete = errors.New("is not complete")

// commitLine matches what follows the release tag in a .commit file: the full
// id of the commit.
var commitLine = regexp.MustCompile(`^[0-9a-f]{40}\n$`)

// These refuse the .commit file of a data directory.
var (
	errRecordAlone  = errors.New("has no data directory")
	errRecordForm   = errors.New("does not hold the tag and the commit of the release")
	errRecordCommit = errors.New("names another commit than the release tag")
)

// errLinked refuses recorded data that is somewhere else: it can change there,
// and TestConformanceUpgrade skips a release that is no real directory.
var errLinked = errors.New("is a link or a special file, not the data itself")

// errMissingTags refuses to take an incomplete list of releases for a complete
// one.
var errMissingTags = errors.New("the release tags are incomplete")

// fetchTags says how to get the tags that releaseTags reads.
const fetchTags = "run `git fetch --tags`, with `--unshallow` in a shallow clone (`fetch-depth: 0` in a workflow)"

// CheckUpgradeData reports what is wrong with the recorded data in the
// repository at root: missing or incomplete data of the previous release, and
// before the freeze too, a record with another commit than that of the release
// tag.
func CheckUpgradeData(root string) error {
	return errors.Join(checkPreviousData(root), checkRecords(root))
}

// checkPreviousData reports missing or incomplete data of the previous release. It is required once the current version is frozen, if
// both have the same major version, whether the previous release was frozen or
// not. The previous release is the latest one of the major version that HEAD
// contains. While HEAD is still the release of the current version, it is the
// one before that.
func checkPreviousData(root string) error {
	version, err := Source{File: versionFile}.Read(os.DirFS(root))
	if err != nil {
		return err
	}
	current, err := FreezeAt(version)
	if err != nil {
		return fmt.Errorf("%s: %w", versionFile, err)
	}
	if !current.Frozen {
		return nil
	}
	release, err := previousRelease(root, version, current)
	if err != nil {
		return fmt.Errorf("find the release before version %s: %w", version, err)
	}
	if release == "" {
		return nil
	}
	if err := checkComplete(root, release); err != nil {
		return fmt.Errorf("version %s must read the data of release %s, and %w", version, release, err)
	}
	return nil
}

// checkComplete reports what the recorded data of release lacks: the directory,
// one of upgradeFiles, or the record of the commit that wrote them. A link is
// not the data: upgradeReleases in api/sdks/go/conformance_test.go, which lists
// the directories that the conformance suite serves, skips one.
func checkComplete(root, release string) error {
	dir := path.Join(UpgradeDir, release)
	record := "run `make upgrade-data FROM=v" + release + "` and commit " + dir + " and " + dir + ".commit"
	if info, err := os.Lstat(filepath.Join(root, dir)); err != nil || !info.IsDir() {
		return fmt.Errorf("%s %w: %s", dir, errNoUpgradeData, record)
	}
	var errs []error
	files := []string{dir + ".commit"}
	for _, file := range upgradeFiles {
		files = append(files, path.Join(dir, file))
	}
	for _, file := range files {
		if _, err := readUnlinked(root, file); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", file, err))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s %w: remove it, %s:\n%w", dir, errIncomplete, record, errors.Join(errs...))
	}
	return nil
}

// checkRecords compares the .commit file of each data directory with the
// release tag.
func checkRecords(root string) error {
	entries, err := os.ReadDir(filepath.Join(root, UpgradeDir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("list the recorded releases: %w", err)
	}
	var errs []error
	for _, e := range entries {
		if e.IsDir() {
			errs = append(errs, checkRecord(root, e.Name()))
		} else if release, ok := strings.CutSuffix(e.Name(), ".commit"); ok {
			errs = append(errs, checkRecordedData(root, release))
		}
	}
	return errors.Join(errs...)
}

// checkRecordedData reports the .commit file of a release without its data.
// Under the freeze nothing can be added to a release that the main branch has,
// and `make upgrade-data` does not write over the file.
func checkRecordedData(root, release string) error {
	dir := path.Join(UpgradeDir, release)
	info, err := os.Lstat(filepath.Join(root, dir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("find the data of %s.commit: %w", dir, err)
	}
	if err == nil && info.IsDir() {
		// git does not keep an empty directory.
		files, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil {
			return fmt.Errorf("find the data of %s.commit: %w", dir, err)
		}
		if len(files) > 0 {
			return nil
		}
	}
	return fmt.Errorf("%s.commit %w: remove it, run `make upgrade-data FROM=v%s` and commit both", dir, errRecordAlone, release)
}

// checkRecord refuses a .commit file that does not hold the tag of release and
// the commit that the tag names. Without the tag it checks the form only, which
// is enough for a source archive and, outside CI, for a clone without tags.
func checkRecord(root, release string) error {
	file, tag := path.Join(UpgradeDir, release+".commit"), "v"+release
	record, err := readUnlinked(root, file)
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	id, ok := strings.CutPrefix(string(record), tag+" ")
	if !ok || !commitLine.MatchString(id) {
		return fmt.Errorf("%s %w: %q", file, errRecordForm, record)
	}
	repository, err := findRepository(root)
	if err != nil {
		return fmt.Errorf("compare %s with the release: %w", file, err)
	}
	if !repository {
		return nil
	}
	// An annotated tag is an object of its own: ^{commit} is what it names.
	commit, err := git(root, "rev-parse", "--verify", "--quiet", "refs/tags/"+tag+"^{commit}")
	if err != nil {
		var exit *exec.ExitError
		// --quiet exits with 1 and no message for a tag that does not exist.
		if errors.As(err, &exit) && exit.ExitCode() == 1 && os.Getenv("CI") == "" {
			return nil
		}
		return fmt.Errorf("%w: compare %s with %s: %w: %s", errMissingTags, file, tag, err, fetchTags)
	}
	if id != string(commit) {
		return fmt.Errorf("%s %w: it has %s, and %s is %s",
			file, errRecordCommit, strings.TrimSpace(id), tag, bytes.TrimSpace(commit))
	}
	return nil
}

// previousRelease returns the latest release of the major version of version
// that HEAD contains and is not the release of version itself. Before the first
// release of a major version it is the latest one of an earlier major version:
// the surfaces may change there, but the upgrade is tested. It is empty when
// there is none either.
func previousRelease(root, version string, current Freeze) (string, error) {
	releases, err := releaseTags(root)
	if err != nil {
		return "", err
	}
	// 1.0.1 and 1.1.0 follow a release of version 1.
	m := semver.FindStringSubmatch(version)
	follows := current.next > 1 && (m[2] != "0" || m[3] != "0")
	for _, release := range releases {
		freeze, err := FreezeAt(release)
		if err != nil {
			return "", err
		}
		if freeze.next > current.next {
			continue
		}
		if freeze.next < current.next && follows {
			break
		}
		if release == version {
			after, err := developmentAfter(root, version)
			if err != nil {
				return "", err
			}
			if !after {
				continue
			}
		}
		return release, nil
	}
	if follows {
		return "", fmt.Errorf("%w: no earlier release of major version %s: %s", errMissingTags, m[1], fetchTags)
	}
	return "", nil
}

// releaseTags returns the versions of the release tags of the root module that
// HEAD contains, the latest first. The tag of another module has the directory
// of the module before the version. No tag at all is an error, and so is a
// shallow clone, which does not show what HEAD contains.
func releaseTags(root string) ([]string, error) {
	shallow, err := git(root, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return nil, fmt.Errorf("list the release tags: %w", err)
	}
	if strings.TrimSpace(string(shallow)) != "false" {
		return nil, fmt.Errorf("%w in a shallow clone: %s", errMissingTags, fetchTags)
	}
	tags, err := git(root, "tag", "--list", "--merged", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("list the release tags: %w", err)
	}
	var releases []string
	for tag := range strings.FieldsSeq(string(tags)) {
		if release, ok := strings.CutPrefix(tag, "v"); ok && semver.MatchString(release) {
			releases = append(releases, release)
		}
	}
	if len(releases) == 0 {
		return nil, fmt.Errorf("%w that HEAD contains: %s", errNoTags, fetchTags)
	}
	// The version sort of git puts rc10 after rc2, Semantic Versioning before it.
	slices.SortFunc(releases, func(a, b string) int { return compareVersions(b, a) })
	return releases, nil
}

// developmentAfter reports whether HEAD, which contains the tag of version,
// holds development after that release. The release target pushes the tagged
// commit and the restore commit together, so HEAD at either of them is still
// the release.
func developmentAfter(root, version string) (bool, error) {
	tag := "v" + version
	commits, err := git(root, "rev-parse", "refs/tags/"+tag+"^{commit}", "HEAD")
	if err != nil {
		return false, fmt.Errorf("compare HEAD with %s: %w", tag, err)
	}
	ids := strings.Fields(string(commits))
	if len(ids) == 2 && ids[0] == ids[1] {
		return false, nil
	}
	restore, err := isRestoreCommit(root, ids[0], version)
	return !restore, err
}

// isRestoreCommit reports whether HEAD is the commit that the release target
// makes directly after the tagged commit release. It changes go.mod files only.
func isRestoreCommit(root, release, version string) (bool, error) {
	out, err := git(root, "show", "--no-patch", "--format=%P%n%s", "HEAD")
	if err != nil {
		return false, fmt.Errorf("read HEAD: %w", err)
	}
	if strings.TrimSpace(string(out)) != release+"\n"+restoreSubject+version {
		return false, nil
	}
	out, err = git(root, "diff", "--name-only", "--no-renames", "-z", release, "HEAD")
	if err != nil {
		return false, fmt.Errorf("compare HEAD with the release: %w", err)
	}
	for file := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if path.Base(file) != "go.mod" {
			return false, nil
		}
	}
	return true, nil
}

// CheckUpgradeUnchanged refuses, under the freeze, a change to the recorded
// data of a release that the main branch has: a changed, removed or added file
// in UpgradeDir or in one of storedDirs, or a link in place of a file or a
// directory. The data of a new release can be added, under a name of its own in
// the directory.
func CheckUpgradeUnchanged(root string) error {
	version, err := Source{File: versionFile}.Read(os.DirFS(root))
	if err != nil {
		return err
	}
	current, err := FreezeAt(version)
	if err != nil {
		return fmt.Errorf("%s: %w", versionFile, err)
	}
	if !current.Frozen {
		return nil
	}
	_, commit, err := trustedBaseline(root, versionFile)
	if err != nil {
		return fmt.Errorf("%s has %w", UpgradeDir, err)
	}
	var errs []error
	for _, dir := range append([]string{UpgradeDir}, storedDirs...) {
		errs = append(errs, checkUnchanged(root, commit, dir))
	}
	return errors.Join(errs...)
}

// checkUnchanged compares the files of dir with those at commit. An entry of
// dir that commit does not have is the data of a new release.
func checkUnchanged(root, commit, dir string) error {
	out, err := git(root, "ls-tree", "-r", "-z", "--name-only", commit, "--", dir)
	if err != nil {
		return fmt.Errorf("list %s on the main branch: %w", dir, err)
	}
	// release returns the entry of dir that has file, which for UpgradeDir is
	// the version.
	release := func(file string) string {
		name, _, _ := strings.Cut(strings.TrimPrefix(file, dir+"/"), "/")
		return strings.TrimSuffix(name, ".commit")
	}
	recorded, releases := map[string]bool{}, map[string]bool{}
	var errs []error
	for file := range strings.SplitSeq(string(out), "\x00") {
		if file == "" {
			continue
		}
		recorded[file], releases[release(file)] = true, true
		was, err := git(root, "show", commit+":./"+file)
		if err != nil {
			return fmt.Errorf("read %s on the main branch: %w", file, err)
		}
		now, err := readUnlinked(root, file)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s %w: %w", file, errUpgradeChanged, err))
		} else if !bytes.Equal(was, now) {
			errs = append(errs, fmt.Errorf("%s %w", file, errUpgradeChanged))
		}
	}
	if len(releases) == 0 {
		return nil
	}
	err = fs.WalkDir(os.DirFS(root), dir, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && !recorded[file] && releases[release(file)] {
			errs = append(errs, fmt.Errorf("%s was added: the data %w", file, errUpgradeChanged))
		}
		return nil
	})
	if err != nil {
		errs = append(errs, fmt.Errorf("walk %s: %w", dir, err))
	}
	return errors.Join(errs...)
}

// readUnlinked reads file, a slash-separated path below root. It refuses a link
// at any place of that path.
func readUnlinked(root, file string) ([]byte, error) {
	name := ""
	for part := range strings.SplitSeq(file, "/") {
		name = path.Join(name, part)
		info, err := os.Lstat(filepath.Join(root, name))
		if err != nil {
			return nil, err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s %w", name, errLinked)
		}
	}
	return os.ReadFile(filepath.Join(root, file)) // #nosec G304 -- a file the main branch or upgradeFiles names
}
