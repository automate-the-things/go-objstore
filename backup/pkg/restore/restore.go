// Package restore rebuilds a snapshot's tree from a repository and verifies a
// repository without writing files. Repository data is treated as untrusted:
// every sealed object is opened and every chunk ID and file digest checked,
// and nothing is written outside the target directory.
package restore

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/jeremyhahn/go-objstore/backup/pkg/repo"
	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
)

// Options are the settings of one restore.
type Options struct {
	// Overwrite replaces existing files and symlinks at the manifest's paths.
	// Without it an existing entry there is refused. A directory is never
	// replaced, and an existing symlink is never passed through.
	Overwrite bool
}

// Stats counts what a restore wrote.
type Stats struct {
	// Files, Dirs and Symlinks count the entries restored.
	Files, Dirs, Symlinks int
	// Bytes is the total size of the files restored.
	Bytes int64
}

// Restore rebuilds snapshot id under the directory target, creating target
// if it is missing. Files get their recorded permission bits and
// modification times, and directories theirs once their entries are in
// place; symlinks keep the times the system gives them.
//
// Each pack the snapshot uses is fetched once. When a pack is missing or
// damaged, or a chunk in it does not open, the other packs the index gives for
// its chunks are read, and Restore fails only when no copy of a chunk opens. A
// pack that was already done is then fetched again. When the indexes give
// different sizes for a chunk, Restore first opens its copies to find the right
// one, and fetches their packs once more for that. Verify reports the damage;
// Restore does not. Any other failure, such as an unreachable store, ends the
// restore at once. File content is written to
// temporary names in the target and moved to its final name only once every
// file has passed its size and digest checks, so a failed check leaves no
// file under a manifest name.
func Restore(ctx context.Context, r *repo.Repository, id seal.ID, target string, opts Options) (*Stats, error) {
	if err := ctx.Err(); err != nil {
		return nil, newError("start", "", "", ErrCanceled, err)
	}
	snap, err := r.ReadSnapshot(ctx, id)
	if err != nil {
		return nil, fromRepo("read snapshot", err)
	}
	root, err := openTarget(target)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	pl, err := newPlan(snap, func(name string) (fs.FileMode, bool) {
		info, err := root.Lstat(filepath.FromSlash(name))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return 0, false
		case err != nil:
			// An entry that cannot be examined is treated as a symlink.
			return fs.ModeSymlink, true
		}
		return info.Mode(), true
	})
	if err != nil {
		return nil, err
	}
	w := &writer{
		ctx:   ctx,
		r:     r,
		root:  root,
		opts:  opts,
		plan:  pl,
		snap:  r.Layout().Name(repo.KindSnapshot, id),
		temps: make([]string, len(pl.files)),
	}
	if err := w.run(); err != nil {
		if cerr := w.cleanup(); cerr != nil {
			return nil, errors.Join(err, cerr)
		}
		return nil, err
	}
	return &w.stats, nil
}

func openTarget(target string) (*os.Root, error) {
	const op = "open target"
	if err := os.MkdirAll(target, 0o700); err != nil {
		if info, serr := os.Stat(target); serr == nil && !info.IsDir() {
			return nil, newError(op, "", target, ErrInvalidTarget, err)
		}
		return nil, newError(op, "", target, ErrFilesystem, err)
	}
	root, err := os.OpenRoot(target)
	if err != nil {
		return nil, newError(op, "", target, ErrFilesystem, err)
	}
	return root, nil
}

// placement is where one chunk of a file goes.
type placement struct {
	file  int
	off   int64
	entry repo.Entry
}

// writer is one restore in progress.
type writer struct {
	ctx     context.Context
	r       *repo.Repository
	root    *os.Root
	opts    Options
	plan    *plan
	snap    string
	stats   Stats
	temps   []string
	created []string
	ix      *repo.Index
	// byPack holds the chunks still to read, and order their packs in the
	// order they are read.
	byPack map[seal.ID][]placement
	order  []seal.ID
}

func (w *writer) run() error {
	for _, n := range w.plan.dirs {
		if err := w.vacant(n); err != nil {
			return err
		}
	}
	for _, n := range w.plan.files {
		if err := w.vacant(n); err != nil {
			return err
		}
	}
	for _, n := range w.plan.links {
		if err := w.vacant(n); err != nil {
			return err
		}
	}
	ix, err := w.r.LoadIndex(w.ctx)
	if err != nil {
		return fromRepo("load index", err)
	}
	w.ix = ix
	if err := w.place(); err != nil {
		return err
	}
	if err := w.makeDirs(); err != nil {
		return err
	}
	if err := w.makeTemps(); err != nil {
		return err
	}
	if err := w.eachPack(func(p *repo.Pack, places []placement) error {
		return w.writeChunks(p.Chunk, places)
	}); err != nil {
		return err
	}
	for i, n := range w.plan.files {
		if err := w.check(n, w.temps[i]); err != nil {
			return err
		}
	}
	return w.commit()
}

// vacant checks the entry already at n's path, if any.
func (w *writer) vacant(n *repo.Node) error {
	const op = "check target"
	info, err := w.root.Lstat(filepath.FromSlash(n.Path))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return newError(op, "", n.Path, ErrFilesystem, err)
	case n.Type == repo.NodeDir && info.IsDir():
		return nil
	case n.Type == repo.NodeDir && info.Mode()&fs.ModeSymlink != 0:
		return newError(op, "", n.Path, ErrUnsafeEntry, errThrough)
	case n.Type != repo.NodeDir && !info.IsDir() && w.opts.Overwrite:
		return nil
	}
	return newError(op, "", n.Path, ErrExists, nil)
}

// place locates every chunk of every file and groups the chunks by pack, in
// the order the packs are first needed.
func (w *writer) place() error {
	w.byPack = map[seal.ID][]placement{}
	sized, err := w.settle()
	if err != nil {
		return err
	}
	for i, n := range w.plan.files {
		var off int64
		for _, c := range n.Chunks {
			e, ok := sized[c]
			if !ok {
				e, ok = w.ix.Lookup(c)
			}
			if !ok {
				err := newError("locate chunk", w.snap, n.Path, ErrUnindexed, nil)
				err.Chunk = c.String()
				return err
			}
			w.enqueue(placement{file: i, off: off, entry: e})
			off += int64(e.Plain)
		}
		if off != n.Size {
			return newError("locate chunk", w.snap, n.Path, ErrCorrupt, errSize)
		}
	}
	return nil
}

// settle returns, for each chunk whose copies disagree on its plain size, the
// first copy that opens. The offsets in a file depend on that size, and only a
// chunk that opens proves it. All copies that open have the same size, because
// the chunk ID authenticates the content. It reads no pack when the copies
// agree.
func (w *writer) settle() (map[seal.ID]repo.Entry, error) {
	seen := map[seal.ID]bool{}
	for _, n := range w.plan.files {
		for _, c := range n.Chunks {
			copies := w.ix.Copies(c)
			if seen[c] || !slices.ContainsFunc(copies, func(e repo.Entry) bool { return e.Plain != copies[0].Plain }) {
				continue
			}
			seen[c] = true
			w.enqueue(placement{entry: copies[0]})
		}
	}
	sized := make(map[seal.ID]repo.Entry, len(seen))
	err := w.eachPack(func(p *repo.Pack, places []placement) error {
		for _, pc := range places {
			if _, err := p.Chunk(pc.entry); err != nil {
				if err := w.retry([]placement{pc}, chunkError(pc.entry, err)); err != nil {
					return err
				}
				continue
			}
			sized[pc.entry.Chunk] = pc.entry
		}
		return nil
	})
	return sized, err
}

// chunkError is the failure err to read the chunk of e.
func chunkError(e repo.Entry, err error) *Error {
	ce := fromRepo("read chunk", err)
	ce.Chunk = e.Chunk.String()
	return ce
}

// enqueue adds pc to the chunks to read from its pack.
func (w *writer) enqueue(pc placement) {
	id := pc.entry.Pack
	if _, queued := w.byPack[id]; !queued {
		w.order = append(w.order, id)
	}
	w.byPack[id] = append(w.byPack[id], pc)
}

// retry handles cause, the failure to read the entries of places. When the data
// is missing or damaged, it queues each place again with the next copy of its
// chunk. It returns cause when there is none, and for any other failure.
func (w *writer) retry(places []placement, cause *Error) error {
	if !errors.Is(cause, repo.ErrCorrupt) {
		return cause
	}
	for _, pc := range places {
		copies := w.ix.Copies(pc.entry.Chunk)
		next := slices.Index(copies, pc.entry) + 1
		if next == len(copies) {
			return cause
		}
		pc.entry = copies[next]
		w.enqueue(pc)
	}
	return nil
}

func (w *writer) makeDirs() error {
	const op = "make directory"
	for _, n := range w.plan.dirs {
		name := filepath.FromSlash(n.Path)
		err := w.root.Mkdir(name, 0o700)
		switch {
		case err == nil:
			w.created = append(w.created, name)
		case errors.Is(err, fs.ErrExist):
			if err := w.vacant(n); err != nil {
				return err
			}
		default:
			return newError(op, "", n.Path, ErrFilesystem, err)
		}
	}
	return nil
}

// tempName returns a fresh name in the directory of the slash path p.
func tempName(p string) string {
	return filepath.FromSlash(path.Join(path.Dir(p), ".restore-"+rand.Text()))
}

func (w *writer) makeTemps() error {
	for i, n := range w.plan.files {
		name := tempName(n.Path)
		f, err := w.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return newError("create file", "", n.Path, ErrFilesystem, err)
		}
		w.temps[i] = name
		if err := f.Close(); err != nil {
			return newError("create file", "", n.Path, ErrFilesystem, err)
		}
	}
	return nil
}

// maxOpenFiles is how many files a restore keeps open while it writes the
// chunks of a pack.
const maxOpenFiles = 16

// eachPack empties the queue: it fetches each queued pack in turn and calls use
// with the chunks queued for it. The chunks of a pack that cannot be read, and
// those use queues again, are read from another pack.
func (w *writer) eachPack(use func(*repo.Pack, []placement) error) error {
	for len(w.order) > 0 {
		id := w.order[0]
		places := w.byPack[id]
		w.order = w.order[1:]
		delete(w.byPack, id)
		if err := w.fill(id, places, use); err != nil {
			return err
		}
	}
	return nil
}

// fill fetches one pack and calls use with places, the chunks to read from it.
func (w *writer) fill(id seal.ID, places []placement, use func(*repo.Pack, []placement) error) error {
	if err := w.ctx.Err(); err != nil {
		return newError("read pack", "", "", ErrCanceled, err)
	}
	p, err := w.r.LoadPack(w.ctx, id)
	if err != nil {
		return w.retry(places, fromRepo("read pack", err))
	}
	return use(p, places)
}

// writeChunks writes the chunks of one pack at places, which it reorders. A
// decoded chunk can be much larger than its blob, so each is decoded once,
// written everywhere it goes, and released before the next is decoded. A chunk
// that does not open is queued to be read from another pack.
func (w *writer) writeChunks(decode func(repo.Entry) ([]byte, error), places []placement) error {
	slices.SortStableFunc(places, func(a, b placement) int {
		return cmp.Or(cmp.Compare(a.entry.Offset, b.entry.Offset),
			bytes.Compare(a.entry.Chunk[:], b.entry.Chunk[:]))
	})
	files := openFiles{w: w, files: map[int]*os.File{}}
	for len(places) > 0 {
		n := 1
		for n < len(places) && places[n].entry == places[0].entry {
			n++
		}
		if err := files.writeChunk(decode, places[:n]); err != nil {
			files.abandon()
			return err
		}
		places = places[n:]
	}
	return files.close()
}

// openFiles holds the temporary files being written, at most maxOpenFiles at
// once.
type openFiles struct {
	w     *writer
	files map[int]*os.File
	// order lists the open files, the least recently used first.
	order []int
}

// writeChunk decodes one chunk and writes it at places, which all name it.
func (o *openFiles) writeChunk(decode func(repo.Entry) ([]byte, error), places []placement) error {
	data, err := decode(places[0].entry)
	if err != nil {
		return o.w.retry(places, chunkError(places[0].entry, err))
	}
	for _, pc := range places {
		f, err := o.get(pc.file)
		if err != nil {
			return err
		}
		if _, err := f.WriteAt(data, pc.off); err != nil {
			return newError("write file", "", o.w.plan.files[pc.file].Path, ErrFilesystem, err)
		}
	}
	return nil
}

// get returns the temporary file of plan file i, open for writing. It closes
// the least recently used file when too many are open.
func (o *openFiles) get(i int) (*os.File, error) {
	if f, ok := o.files[i]; ok {
		at := slices.Index(o.order, i)
		o.order = append(slices.Delete(o.order, at, at+1), i)
		return f, nil
	}
	if len(o.order) == maxOpenFiles {
		if err := o.closeOldest(); err != nil {
			return nil, err
		}
	}
	f, err := o.w.root.OpenFile(o.w.temps[i], os.O_WRONLY, 0)
	if err != nil {
		return nil, newError("write file", "", o.w.plan.files[i].Path, ErrFilesystem, err)
	}
	o.files[i] = f
	o.order = append(o.order, i)
	return f, nil
}

func (o *openFiles) closeOldest() error {
	i := o.order[0]
	f := o.files[i]
	o.order = o.order[1:]
	delete(o.files, i)
	if err := f.Close(); err != nil {
		return newError("write file", "", o.w.plan.files[i].Path, ErrFilesystem, err)
	}
	return nil
}

// close closes every open file and returns the first error.
func (o *openFiles) close() error {
	for len(o.order) > 0 {
		if err := o.closeOldest(); err != nil {
			o.abandon()
			return err
		}
	}
	return nil
}

// abandon closes every open file after a failure, whose error is the one to
// report.
func (o *openFiles) abandon() {
	for _, f := range o.files {
		_ = f.Close()
	}
	o.files, o.order = nil, nil
}

// check reads a restored file back and compares it with its manifest entry.
func (w *writer) check(n *repo.Node, temp string) error {
	const op = "check file"
	f, err := w.root.Open(temp)
	if err != nil {
		return newError(op, "", n.Path, ErrFilesystem, err)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	size, err := io.Copy(h, f)
	if err != nil {
		return newError(op, "", n.Path, ErrFilesystem, err)
	}
	if size != n.Size {
		return newError(op, w.snap, n.Path, ErrCorrupt, errSize)
	}
	if hex.EncodeToString(h.Sum(nil)) != n.SHA256 {
		return newError(op, w.snap, n.Path, ErrCorrupt, errDigest)
	}
	return nil
}

// commit moves every checked file to its final name, makes the symlinks, and
// sets the directories' modes and times, children before their parents.
func (w *writer) commit() error {
	for i, n := range w.plan.files {
		if err := w.vacant(n); err != nil {
			return err
		}
		name := filepath.FromSlash(n.Path)
		if err := w.root.Rename(w.temps[i], name); err != nil {
			return newError("move file", "", n.Path, ErrFilesystem, err)
		}
		w.temps[i] = ""
		if err := w.setAttrs(n); err != nil {
			return err
		}
		w.stats.Files++
		w.stats.Bytes += n.Size
	}
	for _, n := range w.plan.links {
		if err := w.link(n); err != nil {
			return err
		}
		w.stats.Symlinks++
	}
	dirs := slices.Clone(w.plan.dirs)
	slices.Reverse(dirs)
	if w.plan.root != nil {
		dirs = append(dirs, w.plan.root)
	}
	for _, n := range dirs {
		if err := w.setAttrs(n); err != nil {
			return err
		}
		w.stats.Dirs++
	}
	return nil
}

// link makes a symlink under a temporary name and moves it into place.
func (w *writer) link(n *repo.Node) error {
	const op = "make symlink"
	if err := w.vacant(n); err != nil {
		return err
	}
	temp := tempName(n.Path)
	if err := w.root.Symlink(filepath.FromSlash(n.Target), temp); err != nil {
		return newError(op, "", n.Path, ErrFilesystem, err)
	}
	if err := w.root.Rename(temp, filepath.FromSlash(n.Path)); err != nil {
		return newError(op, "", n.Path, ErrFilesystem, errors.Join(err, w.root.Remove(temp)))
	}
	return nil
}

// setAttrs applies a node's permission bits and modification time. Other
// mode bits, such as setuid, are not restored.
func (w *writer) setAttrs(n *repo.Node) error {
	const op = "set attributes"
	name := filepath.FromSlash(n.Path)
	if err := w.root.Chmod(name, n.Mode.Perm()); err != nil {
		return newError(op, "", n.Path, ErrFilesystem, err)
	}
	if err := w.root.Chtimes(name, n.ModTime, n.ModTime); err != nil {
		return newError(op, "", n.Path, ErrFilesystem, err)
	}
	return nil
}

// cleanup removes the temporary files left by a failed restore and the
// directories it made, and returns the first removal that failed.
func (w *writer) cleanup() error {
	var first error
	remove := func(name string) {
		if err := w.root.Remove(name); err != nil && first == nil {
			first = newError("clean up", "", "", ErrFilesystem, err)
		}
	}
	for _, t := range w.temps {
		if t != "" {
			remove(t)
		}
	}
	for i := len(w.created) - 1; i >= 0; i-- {
		remove(w.created[i])
	}
	return first
}
