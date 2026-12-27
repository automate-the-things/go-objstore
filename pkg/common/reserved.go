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

package common

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Names a backend keeps for itself next to the objects it stores. A key that
// would land on one of them is refused by ValidateKey, so a client can never
// read, overwrite or delete the store's own state through the object API.
const (
	// MetadataSuffix ends the name of the sidecar file that holds an
	// object's metadata (the local backend keeps it as <key>.metadata.json).
	MetadataSuffix = ".metadata.json"

	// TempFilePrefix starts the name of a file or directory that is being
	// written and has not been published yet.
	TempFilePrefix = ".tmp-"

	// LifecyclePolicyFile is the default name of the file that persists the
	// lifecycle policies.
	LifecyclePolicyFile = ".lifecycle-policies.json"

	// policyDir is the directory, in the local store's root, that holds a
	// lifecycle policy file with a name other than LifecyclePolicyFile.
	// TempFilePrefix reserves it in every instance, so one with other
	// settings does not offer the file as an object.
	policyDir = TempFilePrefix + "lifecycle"

	// ReplicationPolicyFile is the default name of the file that persists
	// the replication policies.
	ReplicationPolicyFile = ".replication-policies.json"

	// StoreLockName is the name of the lock file in the local store's root.
	// Processes that share a directory lock it to order the moment an object
	// is published against a lifecycle expiry. TempFilePrefix reserves the
	// name in every instance, also in one of an older release.
	StoreLockName = TempFilePrefix + "objstore.lock"
)

// PolicyFileName returns the name of the lifecycle policy file for setting:
// slash-separated and relative to the store's root. An empty setting names
// LifecyclePolicyFile, which every instance reserves, and so does that name in
// any letter case. Any other name is
// cleaned of empty and "." segments and put below ".tmp-lifecycle", which
// every instance reserves too: "conf/p.json" names
// ".tmp-lifecycle/conf/p.json". A result with a "/" is always that directory
// and the cleaned name.
//
// It is the one place that cleans, checks and maps the setting. A setting that
// already starts with ".tmp-lifecycle" gives what the rest of it gives, so a
// name this function returned gives itself. A name the store uses for
// something else is refused, and so is a parent segment, which could lead out
// of the directory. Every refusal wraps ErrInvalidArgument.
func PolicyFileName(setting string) (string, error) {
	if setting == "" {
		return LifecyclePolicyFile, nil
	}
	refuse := func(reason string) (string, error) {
		return "", fmt.Errorf("%w: lifecycle policy file %q %s", ErrInvalidArgument, setting, reason)
	}
	if strings.ContainsRune(setting, 0) {
		return refuse("contains a NUL byte")
	}
	segments := keySegments(setting)
	if len(segments) > 0 && segments[0] == policyDir {
		segments = segments[1:]
	}
	if len(segments) == 0 {
		return refuse("names no file")
	}
	for _, seg := range segments {
		if seg == ".." {
			return refuse("contains a parent directory segment")
		}
		if reservedSegment(seg) != "" {
			return refuse("uses a name reserved for metadata sidecars or temporary files")
		}
	}
	if strings.EqualFold(segments[0], strings.TrimSuffix(MultipartPrefix, "/")) {
		return refuse("is in the multipart staging directory")
	}
	name := strings.Join(segments, "/")
	if SameKey(name, ReplicationPolicyFile) {
		return refuse("is a name the store keeps for another file")
	}
	if SameKey(name, LifecyclePolicyFile) {
		// One spelling, so every process opens and locks the same file where
		// letter case counts. NewPersistentLifecycleManager refuses a store
		// that still holds the file under another one.
		return LifecyclePolicyFile, nil
	}
	return policyDir + "/" + name, nil
}

// PolicyStagingName returns the name a policy file is written under before it
// is renamed over policyFile. The staging file sits beside the policy file
// with TempFilePrefix in front of its base name, so it falls in the reserved
// temp namespace for any policy file name: no object key can name it, and a
// client with object write access cannot plant content to be renamed over the
// policy file. It ends in policyStagingSuffix, which no PolicyLockName does.
func PolicyStagingName(policyFile string) string {
	return besidePolicyFile(policyFile, policyStagingSuffix)
}

// The endings of the files the manager keeps beside a policy file. Neither is
// the end of the other, so the staging name of one policy file is never the
// lock name of another, whatever the two are called.
const (
	policyStagingSuffix = ".staging"
	policyLockSuffix    = ".lock"
)

// besidePolicyFile returns the name of a file in the directory of policyFile:
// TempFilePrefix, the base name of policyFile and suffix.
func besidePolicyFile(policyFile, suffix string) string {
	return filepath.Join(filepath.Dir(policyFile), TempFilePrefix+filepath.Base(policyFile)+suffix)
}

// keySegments splits key into its path segments the way a filesystem would
// resolve them: both separators count, and empty and "." segments vanish.
func keySegments(key string) []string {
	parts := strings.FieldsFunc(key, func(r rune) bool { return r == '/' || r == '\\' })
	out := parts[:0]
	for _, p := range parts {
		if p != "." {
			out = append(out, p)
		}
	}
	return out
}

// SameKey reports whether a and b name the same file below a root once
// "./", backslashes and letter case are set aside.
func SameKey(a, b string) bool {
	sa, sb := keySegments(a), keySegments(b)
	if len(sa) != len(sb) || len(sa) == 0 {
		return false
	}
	for i := range sa {
		if !strings.EqualFold(sa[i], sb[i]) {
			return false
		}
	}
	return true
}

// BelowPolicyFile reports whether key lies below the name of one of the policy
// files. ValidateKey accepts such a key. A backend that keeps its objects as
// files refuses it: storing it would make a directory where the policy file
// belongs.
func BelowPolicyFile(key string) bool {
	segments := keySegments(key)
	return len(segments) > 1 && (SameKey(segments[0], LifecyclePolicyFile) || SameKey(segments[0], ReplicationPolicyFile))
}

// reservedName returns a message when key names a file the backend keeps for
// itself: a metadata sidecar or a name with TempFilePrefix, such as the
// store's lock file, at any depth, or one of the policy files at the top
// level. A key below a policy file's name is not reserved: it is an ordinary
// object except in a file system; see BelowPolicyFile.
func reservedName(key string) string {
	if SameKey(key, LifecyclePolicyFile) || SameKey(key, ReplicationPolicyFile) {
		return fmt.Sprintf("key %q is a reserved policy file name", key)
	}
	for _, seg := range keySegments(key) {
		if msg := reservedSegment(seg); msg != "" {
			return msg
		}
	}
	return ""
}

// reservedSegment returns a message when a path segment is the name of a
// metadata sidecar or of an in-flight temp file.
func reservedSegment(seg string) string {
	lower := strings.ToLower(seg)
	if strings.HasSuffix(lower, MetadataSuffix) {
		return fmt.Sprintf("key cannot end a path segment in the reserved suffix %q", MetadataSuffix)
	}
	if strings.HasPrefix(lower, TempFilePrefix) {
		return fmt.Sprintf("key cannot start a path segment with the reserved prefix %q", TempFilePrefix)
	}
	return ""
}
