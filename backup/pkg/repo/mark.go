package repo

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
)

const markVersion = 1

// Marked is a pack that no backup may reuse, with the time it was first marked.
type Marked struct {
	Pack  seal.ID   `json:"pack"`
	Since time.Time `json:"since"`
}

// Mark is a record of packs no backup may reuse. A prune run writes one that
// names the packs it found unreferenced, and those a mark named before that are
// in use and damaged. MarkDamaged writes one for damaged packs only. A mark does
// not say which of the two a pack is. A backup writes none.
//
// A backup reads every mark before it loads the index and neither reuses a
// marked pack nor writes a pack under a marked name, so a pack that stays
// unreferenced for a full grace period can be removed while backups run.
// LoadIndex prefers a copy of a chunk in a pack that no mark names.
type Mark struct {
	Version int       `json:"version"`
	Time    time.Time `json:"time"`
	Packs   []Marked  `json:"packs"`
}

// WriteMark stores m and returns its ID.
func (r *Repository) WriteMark(ctx context.Context, m *Mark) (seal.ID, error) {
	const op = "write mark"
	m.Version = markVersion
	plain, err := json.Marshal(m)
	if err != nil {
		return seal.ID{}, newError(op, "", ErrCorrupt, err)
	}
	return r.putSealed(ctx, op, KindMark, plain)
}

// MarkDamaged writes a mark that names packs, which the caller found missing or
// damaged, so that LoadIndex prefers any other copy of their chunks and no later
// backup reuses them.
//
// The mark repeats nothing from the stored marks. A prune run can clear one of
// those at any time, and a copy of its grace period would let a later run remove
// a pack that a backup has begun to use again.
func (r *Repository) MarkDamaged(ctx context.Context, at time.Time, packs []seal.ID) error {
	at = at.UTC()
	m := &Mark{Time: at, Packs: make([]Marked, 0, len(packs))}
	for _, id := range packs {
		m.Packs = append(m.Packs, Marked{Pack: id, Since: at})
	}
	_, err := r.WriteMark(ctx, m)
	return err
}

// ReadMark loads and opens the mark id.
func (r *Repository) ReadMark(ctx context.Context, id seal.ID) (*Mark, error) {
	const op = "read mark"
	plain, err := r.getSealed(ctx, op, KindMark, id)
	if err != nil {
		return nil, err
	}
	var m Mark
	if err := json.Unmarshal(plain, &m); err != nil {
		return nil, newError(op, r.layout.Name(KindMark, id), ErrCorrupt, err)
	}
	if m.Version != markVersion {
		return nil, newError(op, r.layout.Name(KindMark, id), ErrCorrupt, nil)
	}
	return &m, nil
}

// ListMarks returns the IDs of every mark, in name order.
func (r *Repository) ListMarks(ctx context.Context) ([]seal.ID, error) {
	return r.listIDs(ctx, "list marks", KindMark)
}

// Condemned returns every pack that any mark names.
func (r *Repository) Condemned(ctx context.Context) (map[seal.ID]bool, error) {
	ids, err := r.ListMarks(ctx)
	if err != nil {
		return nil, err
	}
	packs := make(map[seal.ID]bool)
	for _, id := range ids {
		m, err := r.ReadMark(ctx, id)
		if err != nil {
			return nil, err
		}
		for _, p := range m.Packs {
			packs[p.Pack] = true
		}
	}
	return packs, nil
}

// ListPacks returns the IDs of every pack, in name order.
func (r *Repository) ListPacks(ctx context.Context) ([]seal.ID, error) {
	return r.listIDs(ctx, "list packs", KindPack)
}
