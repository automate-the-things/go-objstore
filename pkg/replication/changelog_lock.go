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

package replication

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
)

// changeLogLocks holds one *sync.Mutex for each log path used in this process.
var changeLogLocks sync.Map

// noFileLocks makes the warning about missing file locks appear once.
var noFileLocks sync.Once

// lockChangeLog waits until no other writer uses the log at path and keeps them
// out until unlock is called. The file lock is on a file of its own, because a
// rewrite and a rotation replace the log file. The lock file is never removed:
// a writer that waits for it would then hold a lock that nobody else sees.
func lockChangeLog(path string) (unlock func(), err error) {
	value, _ := changeLogLocks.LoadOrStore(lockKey(path), new(sync.Mutex))
	inProcess := value.(*sync.Mutex) //nolint:forcetypeassert // the map holds nothing else
	inProcess.Lock()

	file, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600) // #nosec G304 -- path from configuration
	if err != nil {
		inProcess.Unlock()
		return nil, err
	}
	// Closing the file releases the lock on it.
	unlock = func() {
		_ = file.Close()
		inProcess.Unlock()
	}

	err = lockFile(file)
	if errors.Is(err, errors.ErrUnsupported) {
		noFileLocks.Do(func() {
			slog.Warn("There are no file locks here: only one process may use the change log", "file", path)
		})
		return unlock, nil
	}
	if err != nil {
		unlock()
		return nil, fmt.Errorf("%s: %w", file.Name(), err)
	}
	return unlock, nil
}

// lockKey returns one name for all spellings of the path of a log.
func lockKey(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	dir, name := filepath.Split(path)
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return filepath.Join(dir, name)
}
