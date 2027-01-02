package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/jeremyhahn/go-objstore/backup/internal/schedule"
	"github.com/jeremyhahn/go-objstore/backup/pkg/backup"
	"github.com/jeremyhahn/go-objstore/backup/pkg/prune"
	"github.com/jeremyhahn/go-objstore/backup/pkg/repo"
	"github.com/jeremyhahn/go-objstore/backup/pkg/restore"
	"github.com/jeremyhahn/go-objstore/backup/pkg/srcsnap"
	"github.com/jeremyhahn/go-objstore/backup/pkg/store"
)

const serviceHelp = `Usage: objstore-backup service --config <file> [--check]

Run as a long-lived service that backs the configured sources up on a
schedule and, if the configuration has a prune section, prunes after each
backup as the separate prune identity. The configuration is a JSON file that
group and others cannot write; docs/backup-agent/README.md describes it.

Each run reads the passphrase from its file, opens the repository, backs up,
prunes, and closes the repository, which destroys the data key until the next
run. SIGINT, SIGTERM or a Windows service stop request ends the service: the
current run is abandoned, which leaves the repository consistent.

With source_snapshot set, each run reads the sources from snapshots of their
volumes and removes them after; leftovers of an interrupted run are removed
at start and before each run.

With a verify section, the service also checks every snapshot on that
section's own schedule, as the backup identity, and logs the result. A verify
and a backup or prune never run at the same time: one waits for the other.

--check loads and checks the configuration file, connects with the backup
connection and, if there is a prune section, the prune connection, and lists
the server's lifecycle policies through each. It fails if a delete or archive
policy covers the repository or if the policies cannot be listed. It reads and
changes nothing in the repository, and exits.
`

func cmdService(ctx context.Context, e *env, args []string) int {
	const name = "service"
	fs := newFlags(name)
	path := fs.String("config", "", "configuration file (required)")
	check := fs.Bool("check", false, "check the configuration file, the connections and the server's lifecycle policies, and exit")
	if _, code, ok := e.parse(name, serviceHelp, fs, args, 0, 0); !ok {
		return code
	}
	if *path == "" {
		return e.usageError(name, errors.New("--config is required"))
	}
	cfg, err := loadConfig(*path)
	if err != nil {
		return e.fail(name, err)
	}
	if *check {
		if err := e.checkServers(ctx, cfg); err != nil {
			return e.fail(name, err)
		}
		fmt.Fprintf(e.stdout, "configuration %s is valid: %d sources, %s\n", *path, len(cfg.sources), cfg.schedule)
		return exitOK
	}
	logOut, closeLog, err := cfg.logWriter(e.stderr)
	if err != nil {
		return e.fail(name, err)
	}
	defer closeLog()
	log := cfg.logger(logOut)
	if err := serve(ctx, func(ctx context.Context) error { return e.service(ctx, cfg, log) }); err != nil {
		log.Error("service failed", "error", err.Error())
		return e.fail(name, err)
	}
	return exitOK
}

// checkServers connects as the backup identity and, if the service prunes, as
// the prune identity, and guards the repository through each connection.
func (e *env) checkServers(ctx context.Context, cfg *serviceConfig) error {
	check := func(what string, conn *connFlags) error {
		st, closer, err := e.dial(ctx, conn)
		if err != nil {
			return fmt.Errorf("%s connection: %w", what, err)
		}
		if err := errors.Join(guardConn(ctx, st, conn, cfg.repo.repo), closer()); err != nil {
			return fmt.Errorf("%s connection: %w", what, err)
		}
		return nil
	}
	err := check("backup", &cfg.conn)
	if cfg.prune != nil {
		err = errors.Join(err, check("prune", &cfg.prune.conn))
	}
	return err
}

// guardConn is guard with the request timeout of conn, if one is set: the
// SDK's gRPC client does not apply it to the policy listing.
func guardConn(ctx context.Context, st store.Store, conn *connFlags, repoPrefix string) error {
	if conn.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, conn.timeout)
		defer cancel()
	}
	return guard(ctx, st, repoPrefix)
}

// logWriter is where the service logs: the log file if one is set, which
// is created with no group or other permissions, or else w.
func (c *serviceConfig) logWriter(w io.Writer) (io.Writer, func(), error) {
	if c.logFile == "" {
		return w, func() {}, nil
	}
	f, err := os.OpenFile(c.logFile, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("log file %s: %w", c.logFile, pathless(err))
	}
	return f, func() { _ = f.Close() }, nil
}

func (c *serviceConfig) logger(w io.Writer) *slog.Logger {
	if c.logFormat == "json" {
		return slog.New(slog.NewJSONHandler(w, nil))
	}
	return slog.New(slog.NewTextHandler(w, nil))
}

// service runs the schedule until ctx is done.
func (e *env) service(ctx context.Context, cfg *serviceConfig, log *slog.Logger) error {
	log.Info("service started", "schedule", cfg.schedule.String(), "jitter", cfg.schedule.Jitter().String(),
		"sources", len(cfg.sources), "prune", cfg.prune != nil, "source_snapshot", string(cfg.snap.Method))
	snap, err := e.snapshotter(cfg.snap, log)
	if err != nil {
		return err
	}
	if cfg.snap.Method != srcsnap.None {
		if err := snap.Sweep(ctx, cfg.sources); err != nil {
			log.Warn("source snapshot sweep failed", "method", string(cfg.snap.Method), "error", err.Error())
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	turn := make(turns, 1)
	if cfg.verify != nil {
		log.Info("verify scheduled", "schedule", cfg.verify.String(), "jitter", cfg.verify.Jitter().String())
		wg.Go(func() {
			// Run ends only with ctx's error, which the backup loop reports.
			_ = e.loop(*cfg.verify, "next verify", log).Run(ctx, func(ctx context.Context) {
				turn.take(ctx, func() { e.verifyOnce(ctx, cfg, log) }, e.ran)
			})
		})
	}
	n := 0
	err = e.loop(cfg.schedule, "next run", log).Run(ctx, func(ctx context.Context) {
		turn.take(ctx, func() {
			n++
			e.runOnce(ctx, cfg, snap, log.With("run", n))
		}, e.ran)
	})
	cancel()
	wg.Wait()
	if errors.Is(err, context.Canceled) {
		log.Info("service stopped", "runs", n)
		return nil
	}
	return err
}

// loop is a loop on sched that logs each due time as msg.
func (e *env) loop(sched schedule.Schedule, msg string, log *slog.Logger) *schedule.Loop {
	return &schedule.Loop{
		Schedule: sched,
		Clock:    e.clock,
		Due:      func(at time.Time) { log.Info(msg, "at", at) },
	}
}

// turns lets one job of the service run at a time. It has room for one token,
// which the running job holds.
type turns chan struct{}

// take waits until no other job runs and then calls job and, if set, ran. It
// calls neither if ctx is done first.
func (t turns) take(ctx context.Context, job, ran func()) {
	select {
	case t <- struct{}{}:
	case <-ctx.Done():
		return
	}
	defer func() { <-t }()
	if ctx.Err() != nil {
		return
	}
	job()
	if ran != nil {
		ran()
	}
}

// runOnce backs every source up and then prunes. It logs every outcome and
// returns nothing: a failed run leaves the service waiting for the next.
func (e *env) runOnce(ctx context.Context, cfg *serviceConfig, snap *srcsnap.Snapshotter, log *slog.Logger) {
	began := time.Now()
	log.Info("run started")
	saved, err := e.backupAll(ctx, cfg, snap, log)
	if err == nil && cfg.prune != nil {
		err = e.pruneOnce(ctx, cfg, log)
	}
	if err != nil {
		log.Error("run failed", "snapshots", saved, "duration", time.Since(began), "error", err.Error())
		return
	}
	log.Info("run finished", "snapshots", saved, "duration", time.Since(began))
}

// backupAll opens the repository as the backup identity, backs each source
// up, and closes the repository, so the data key is destroyed. It goes on
// past a failed source and returns the snapshots saved and every error.
func (e *env) backupAll(ctx context.Context, cfg *serviceConfig, snap *srcsnap.Snapshotter, log *slog.Logger) (saved int, err error) {
	s, st, err := e.connect(ctx, &cfg.conn, &cfg.repo, 0)
	if err != nil {
		return 0, err
	}
	r, err := repo.Open(ctx, st, cfg.repo.repo, s.provider)
	if err != nil {
		return 0, errors.Join(err, s.close())
	}
	set, err := snapshot(ctx, snap, cfg.sources, log)
	if err != nil {
		return 0, errors.Join(err, r.Close(), s.close())
	}
	// The snapshots go before the repository closes, and on every path out,
	// a panic included.
	closed := false
	defer func() {
		if !closed {
			err = errors.Join(err, set.Close())
		}
	}()
	var errs []error
	for _, src := range cfg.sources {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		began := time.Now()
		res, err := backup.Run(ctx, r, src, backup.Options{Host: cfg.host, ReadFrom: set.Path(src), Skip: set.Skip()})
		if err != nil {
			log.Error("backup failed", "source", src, "duration", time.Since(began), "error", err.Error())
			errs = append(errs, err)
			continue
		}
		saved++
		st := res.Stats
		log.Info("snapshot saved", "source", src, "snapshot", res.Snapshot.String(),
			"files", st.Files, "dirs", st.Dirs, "symlinks", st.Symlinks, "skipped", st.Skipped,
			"bytes", st.Bytes, "new_chunks", st.ChunksNew, "new_bytes", st.BytesNew,
			"deduplicated_chunks", st.ChunksDeduped, "packs_written", st.PacksWritten,
			"duration", time.Since(began))
	}
	closed = true
	errs = append(errs, set.Close(), r.Close(), s.close())
	return saved, errors.Join(errs...)
}

// pruneOnce applies the retention policy as the prune identity, with its
// own connection, and closes the repository.
func (e *env) pruneOnce(ctx context.Context, cfg *serviceConfig, log *slog.Logger) error {
	began := time.Now()
	s, st, err := e.connect(ctx, &cfg.prune.conn, &cfg.repo, 0)
	if err != nil {
		return err
	}
	if err := guardConn(ctx, st, &cfg.prune.conn, cfg.repo.repo); err != nil {
		return errors.Join(err, s.close())
	}
	pr, err := prune.Open(ctx, st, cfg.repo.repo, s.provider)
	if err != nil {
		return errors.Join(err, s.close())
	}
	rep, err := pr.Run(ctx, cfg.prune.policy, cfg.prune.opts)
	if err = errors.Join(err, pr.Close(), s.close()); err != nil {
		return err
	}
	for _, g := range rep.Groups {
		log.Info("prune group", "host", g.Host, "root", g.Root, "kept", len(g.Kept), "forgotten", len(g.Forgotten))
	}
	log.Info("prune finished", "kept", len(rep.Kept), "forgotten", len(rep.Forgotten),
		"marked_packs", rep.Marked, "removed_packs", len(rep.Removed), "removed_bytes", rep.RemovedBytes,
		"partial_packs", rep.Partial, "unused_bytes", rep.UnusedBytes, "duration", time.Since(began))
	return nil
}

// verifyOnce checks every snapshot and logs the result, which is the
// restore-test evidence of the backups. It returns nothing: whatever it finds,
// the service goes on.
func (e *env) verifyOnce(ctx context.Context, cfg *serviceConfig, log *slog.Logger) {
	began := time.Now()
	rep, err := e.verifyAll(ctx, cfg)
	var problems []*restore.Error
	if rep != nil {
		problems = rep.Problems
	}
	level := slog.LevelInfo
	if len(problems) > 0 {
		level = slog.LevelError
	}
	switch {
	case err == nil:
		log.Log(ctx, level, "verify finished", "snapshots", rep.Snapshots, "problems", len(problems),
			"duration", time.Since(began))
	case ctx.Err() != nil:
		log.Info("verify canceled", "duration", time.Since(began))
	default:
		log.Error("verify failed", "duration", time.Since(began), "error", err.Error())
	}
	// A verify that did not finish may have found problems before it ended.
	for _, p := range problems {
		log.Error("verify problem", "object", p.Object, "error", p.Error())
	}
}

// verifyAll opens the repository as the backup identity, checks every
// snapshot, and closes the repository. Its error means the check did not
// finish; the faults a finished check found are in the report only.
func (e *env) verifyAll(ctx context.Context, cfg *serviceConfig) (*restore.Report, error) {
	s, st, err := e.connect(ctx, &cfg.conn, &cfg.repo, 0)
	if err != nil {
		return nil, err
	}
	if err := guardConn(ctx, st, &cfg.conn, cfg.repo.repo); err != nil {
		return nil, errors.Join(err, s.close())
	}
	r, err := repo.Open(ctx, st, cfg.repo.repo, s.provider)
	if err != nil {
		return nil, errors.Join(err, s.close())
	}
	rep, err := restore.Verify(ctx, r, restore.VerifyOptions{})
	// A finished check returns its problems joined, a stopped one returns the
	// single error that ended it. The problems are in the report either way.
	if _, stopped := err.(*restore.Error); !stopped {
		err = nil
	}
	return rep, errors.Join(err, r.Close(), s.close())
}
