package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	objstore "github.com/jeremyhahn/go-objstore/api/sdks/go"
	"github.com/jeremyhahn/go-objstore/backup/internal/policyguard"
	"github.com/jeremyhahn/go-objstore/backup/pkg/store"
)

const token = "bearer-token-0123456789"

// stepClock is a clock that moves only when the loop sleeps on it: each
// After advances it by the wait at once.
type stepClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *stepClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	ch := make(chan time.Time, 1)
	ch <- c.now
	return ch
}

// noRemove is the backup identity's view of the store: it fails the test
// if anything is removed through it.
type noRemove struct {
	*policyStore
	t      *testing.T
	onList func(prefix string) error
}

func (s noRemove) List(ctx context.Context, prefix string) ([]string, error) {
	if s.onList != nil {
		if err := s.onList(prefix); err != nil {
			return nil, err
		}
	}
	return s.Memory.List(ctx, prefix)
}

func (s noRemove) Remove(context.Context, string) error {
	s.t.Error("the backup identity removed an object")
	return errors.New("permission denied")
}

// countRemove is the prune identity's view of the store.
type countRemove struct {
	*policyStore
	n *int
}

func (s countRemove) Remove(ctx context.Context, name string) error {
	*s.n++
	return s.Memory.Remove(ctx, name)
}

// logBuffer is a log the service's loops write while a test reads it.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// count is how many records msg has.
func (l *logBuffer) count(msg string) int {
	return strings.Count(l.String(), fmt.Sprintf(`"msg":%q`, msg))
}

// serviceRun runs the service with config until stop returns true after a
// run, and returns the exit code and every log record.
func (h *harness) serviceRun(config string, stop func(run int) bool, removes *int) (int, []map[string]any) {
	h.t.Helper()
	return h.serviceRunWith(config, func(run int, _ *logBuffer) bool { return stop(run) }, removes, nil)
}

// serviceRunWith is serviceRun with a stop that also sees the log, and with
// onList, if set, called before the backup identity lists names; its error
// fails the listing. A verify counts as a run. It fails the test if two
// connections are ever open at once, which means two runs overlap.
func (h *harness) serviceRunWith(config string, stop func(run int, log *logBuffer) bool, removes *int,
	onList func(cancel func(), prefix string) error) (int, []map[string]any) {
	h.t.Helper()
	h.secrets = append(h.secrets, token)
	path := h.file("service.json", config, 0o600)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout bytes.Buffer
	var stderr logBuffer
	var sessions atomic.Int32
	runs := 0
	e := &env{
		stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr,
		open: func(ctx context.Context, cfg *objstore.ClientConfig) (store.PruneStore, func() error, error) {
			_, closer, err := h.open(ctx, cfg)
			if err != nil {
				return nil, nil, err
			}
			if n := sessions.Add(1); n != 1 {
				h.t.Errorf("%d connections are open: two runs overlap", n)
			}
			done := func() error {
				sessions.Add(-1)
				return closer()
			}
			if strings.HasPrefix(cfg.Address, "prune.") {
				return countRemove{h.st, removes}, done, nil
			}
			st := noRemove{policyStore: h.st, t: h.t}
			if onList != nil {
				st.onList = func(prefix string) error { return onList(cancel, prefix) }
			}
			return st, done, nil
		},
		clock: &stepClock{now: time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)},
		snap:  h.snap,
		ran: func() {
			runs++
			if stop(runs, &stderr) {
				cancel()
			}
		},
	}
	code := runWith(ctx, e, []string{"service", "--config", path})
	if n := sessions.Load(); n != 0 {
		h.t.Errorf("the service returned with %d connections open", n)
	}
	for _, s := range h.secrets {
		if strings.Contains(stderr.String(), s) || strings.Contains(stdout.String(), s) {
			h.t.Fatalf("a secret reached the output:\n%s", stderr.String())
		}
	}
	var logs []map[string]any
	for line := range strings.Lines(stderr.String()) {
		if !strings.HasPrefix(line, "{") {
			continue // a command error, not a log record
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			h.t.Fatalf("log line %q: %v", line, err)
		}
		logs = append(logs, rec)
	}
	return code, logs
}

func pick(logs []map[string]any, msg string) []map[string]any {
	var out []map[string]any
	for _, r := range logs {
		if r["msg"] == msg {
			out = append(out, r)
		}
	}
	return out
}

func (h *harness) serviceConfig(src, extra string) string {
	tok := h.file("token", token+"\n", 0o600)
	return fmt.Sprintf(`{
  "connection": {"address": "backup.example:9000", "token_file": %q},
  "repo": "hosts/a", "passphrase_file": %q, "sources": [%q], "host": "web1",
  "schedule": {"every": "1h"}, "log_format": "json"%s
}`, tok, h.pass, src, extra)
}

func TestServiceRuns(t *testing.T) {
	h := newHarness(t)
	h.must(exitOK, h.repo("init")...)
	src := h.source(map[string]string{"a.txt": strings.Repeat("alpha ", 5000), "d/b.txt": "bravo"})
	removes := 0
	cfg := h.serviceConfig(src, `,
  "prune": {"connection": {"address": "prune.example:9000", "token_file": "`+filepath.ToSlash(filepath.Join(h.dir, "token"))+`"}, "keep_last": 1}`)
	code, logs := h.serviceRun(cfg, func(run int) bool {
		if run == 1 {
			if err := os.WriteFile(filepath.Join(src, "c.txt"), []byte("charlie"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return run == 2
	}, &removes)
	if code != exitOK {
		t.Fatalf("service = %d\nlogs: %v", code, logs)
	}
	saved := pick(logs, "snapshot saved")
	if len(saved) != 2 || saved[0]["snapshot"] == saved[1]["snapshot"] {
		t.Fatalf("snapshots saved = %v", saved)
	}
	if saved[0]["files"] != 2.0 || saved[1]["files"] != 3.0 || saved[1]["deduplicated_chunks"].(float64) < 1 ||
		saved[1]["new_bytes"] != float64(len("charlie")) || saved[0]["source"] != src {
		t.Errorf("the second run is not incremental: %v", saved)
	}
	for _, msg := range []string{"service started", "service stopped"} {
		if len(pick(logs, msg)) != 1 {
			t.Errorf("%q logged %d times", msg, len(pick(logs, msg)))
		}
	}
	if n := len(pick(logs, "run finished")); n != 2 || len(pick(logs, "run started")) != 2 {
		t.Errorf("%d runs finished", n)
	}
	pruned := pick(logs, "prune finished")
	if len(pruned) != 2 || pruned[1]["forgotten"] != 1.0 || pruned[1]["kept"] != 1.0 {
		t.Fatalf("prune = %v", pruned)
	}
	if groups := pick(logs, "prune group"); len(groups) != 2 || groups[1]["root"] != src || groups[1]["host"] == "" ||
		groups[1]["kept"] != 1.0 || groups[1]["forgotten"] != 1.0 {
		t.Fatalf("prune groups = %v", groups)
	}
	if removes == 0 {
		t.Error("prune removed nothing through the prune identity")
	}
	// Each run connected as the backup identity, then as the prune
	// identity, and the prune identity used its own token.
	var addrs []string
	for _, c := range h.configs[1:] {
		addrs = append(addrs, c.Address)
		if c.Token != token {
			t.Errorf("connection to %s without the token", c.Address)
		}
	}
	if want := "backup.example:9000 prune.example:9000 backup.example:9000 prune.example:9000"; strings.Join(addrs, " ") != want {
		t.Errorf("connections = %v, want %s", addrs, want)
	}
	out := h.must(exitOK, h.repo("snapshots", "--json")...)
	if !strings.Contains(out, saved[1]["snapshot"].(string)) || strings.Contains(out, saved[0]["snapshot"].(string)) {
		t.Errorf("snapshots after prune: %s", out)
	}
}

func TestServiceFailures(t *testing.T) {
	h := newHarness(t)
	h.must(exitOK, h.repo("init")...)
	src := h.source(map[string]string{"a.txt": "alpha"})

	// A missing source and a wrong passphrase fail their runs, logged, and
	// the service goes on to the next run.
	cfg := h.serviceConfig(src, "")
	cfg = strings.Replace(cfg, fmt.Sprintf("[%q]", src), fmt.Sprintf("[%q, %q]", filepath.Join(src, "missing"), src), 1)
	code, logs := h.serviceRun(cfg, func(run int) bool {
		if run == 1 {
			if err := os.WriteFile(h.pass, []byte("wrong passphrase\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return run == 2
	}, nil)
	if code != exitOK {
		t.Fatalf("service = %d", code)
	}
	failed := pick(logs, "run failed")
	if len(failed) != 2 || len(pick(logs, "backup failed")) != 1 || failed[0]["snapshots"] != 1.0 || failed[1]["snapshots"] != 0.0 {
		t.Fatalf("failed runs = %v", failed)
	}
	if err := os.WriteFile(h.pass, []byte(passphrase+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// A failed backup skips the prune.
	removes := 0
	cfg = strings.Replace(h.serviceConfig(filepath.Join(src, "missing"), `, "prune": {"connection": {"address": "prune.example:9000"}, "keep_last": 1}`), `"every": "1h"`, `"daily": "03:00"`, 1)
	h.configs = nil
	if code, logs = h.serviceRun(cfg, func(int) bool { return true }, &removes); code != exitOK || len(pick(logs, "prune finished")) != 0 {
		t.Fatalf("service = %d, logs %v", code, logs)
	}
	for _, c := range h.configs {
		if strings.HasPrefix(c.Address, "prune.") {
			t.Error("prune ran after a failed backup")
		}
	}

	// The connection fails.
	h.openErr = errors.New("connection refused")
	if code, logs = h.serviceRun(h.serviceConfig(src, ""), func(int) bool { return true }, nil); code != exitOK ||
		len(pick(logs, "run failed")) != 1 {
		t.Fatalf("service = %d, logs %v", code, logs)
	}
	h.openErr = nil

	// The prune identity's token file is refused.
	bad := h.file("bad-token", token, 0o644)
	cfg = h.serviceConfig(src, `, "prune": {"connection": {"address": "prune.example:9000", "token_file": "`+filepath.ToSlash(bad)+`"}, "keep_last": 1}`)
	if code, logs = h.serviceRun(cfg, func(int) bool { return true }, &removes); code != exitOK ||
		len(pick(logs, "run failed")) != 1 || !strings.Contains(fmt.Sprint(logs), "token file") {
		t.Fatalf("service = %d, logs %v", code, logs)
	}
}

func TestServiceCommand(t *testing.T) {
	h := newHarness(t)
	src := h.source(map[string]string{"a.txt": "alpha"})
	cfg := h.file("c.json", h.serviceConfig(src, ""), 0o600)
	if out := h.must(exitOK, "service", "--config", cfg, "--check"); !strings.Contains(out, "is valid: 1 sources, every 1h0m0s") {
		t.Errorf("--check = %q", out)
	}
	h.must(exitUsage, "service")
	h.must(exitUsage, "service", "--config", cfg, "extra")
	h.must(exitOK, "service", "-h")
	h.must(exitFailure, "service", "--config", filepath.Join(h.dir, "missing.json"))
	inline := h.file("inline.json", `{"passphrase": "`+passphrase+`"}`, 0o600)
	if code, _, errOut := h.run("", "service", "--config", inline); code != exitFailure || !strings.Contains(errOut, "holds a secret inline") {
		t.Errorf("an inline passphrase = %d: %s", code, errOut)
	}

	// The log goes to the log file, created private; a log file that cannot
	// be opened fails the service.
	logFile := filepath.Join(h.dir, "service.log")
	cfg = strings.Replace(h.serviceConfig(src, `, "log_file": "`+filepath.ToSlash(logFile)+`"`), `"log_format": "json"`, `"log_format": "text"`, 1)
	h.must(exitOK, "init", "--address", "backup.example:9000", "--repo", "hosts/a", "--passphrase-file", h.pass)
	if code, logs := h.serviceRun(cfg, func(int) bool { return true }, nil); code != exitOK || len(logs) != 0 {
		t.Fatalf("service = %d, stderr logs %v", code, logs)
	}
	b, err := os.ReadFile(logFile)
	if err != nil || !strings.Contains(string(b), "msg=\"snapshot saved\"") || strings.Contains(string(b), passphrase) {
		t.Fatalf("log file: %v\n%s", err, b)
	}
	cfg = strings.Replace(cfg, filepath.ToSlash(logFile), filepath.ToSlash(filepath.Join(h.dir, "no", "dir", "x.log")), 1)
	if code, _ := h.serviceRun(cfg, func(int) bool { return true }, nil); code != exitFailure {
		t.Fatalf("an unopenable log file = %d", code)
	}
}

func TestServicePolicies(t *testing.T) {
	h := newHarness(t)
	h.must(exitOK, h.repo("init")...)
	src := h.source(map[string]string{"a.txt": "alpha"})
	config := h.serviceConfig(src, `, "prune": {"connection": {"address": "prune.example:9000"}, "keep_last": 1}`)
	path := h.file("c.json", config, 0o600)
	backupOnly := h.file("backup-only.json", h.serviceConfig(src, ""), 0o600)

	// --check connects as each identity, and reads nothing of the repository.
	h.configs = nil
	h.must(exitOK, "service", "--config", path, "--check")
	h.must(exitOK, "service", "--config", backupOnly, "--check")
	var addrs []string
	for _, c := range h.configs {
		addrs = append(addrs, c.Address)
	}
	if want := "backup.example:9000 prune.example:9000 backup.example:9000"; strings.Join(addrs, " ") != want {
		t.Errorf("--check connected to %v, want %s", addrs, want)
	}

	checkFails := func(what string, wants ...string) {
		t.Helper()
		code, out, errOut := h.run("", "service", "--config", path, "--check")
		if code != exitFailure || out != "" {
			t.Errorf("%s: --check = %d, stdout %q", what, code, out)
		}
		for _, want := range wants {
			if !strings.Contains(errOut, want) {
				t.Errorf("%s: --check stderr %q does not contain %q", what, errOut, want)
			}
		}
	}
	h.openErr = errors.New("connection refused")
	checkFails("no server", "backup connection: connection refused", "prune connection: connection refused")
	h.openErr = nil
	h.st.setPolicies(errors.New("permission denied"))
	checkFails("listing fails", "backup connection: the lifecycle policies", "prune connection: the lifecycle policies")
	h.st.setPolicies(nil, policyguard.Policy{ID: "cold", Prefix: "hosts/", Action: policyguard.ActionArchive})
	checkFails("archive", `policy "cold" (action archive, prefix "hosts/")`)
	h.st.setPolicies(nil, policyguard.Policy{ID: "expire", Prefix: "hosts/a/", Action: policyguard.ActionDelete})
	checkFails("delete", `policy "expire" (action delete, prefix "hosts/a/")`)

	// The service still backs up, but its prune is refused and removes nothing.
	removes := 0
	code, logs := h.serviceRun(config, func(run int) bool { return run == 2 }, &removes)
	failed := pick(logs, "run failed")
	if code != exitOK || len(failed) != 2 || len(pick(logs, "snapshot saved")) != 2 || len(pick(logs, "prune finished")) != 0 {
		t.Fatalf("service = %d, logs %v", code, logs)
	}
	if removes != 0 || !strings.Contains(fmt.Sprint(failed), `policy "expire"`) {
		t.Errorf("%d removals, failed runs %v", removes, failed)
	}
}

// TestServicePolicyTimeout has a server that never answers a policy listing:
// each guard of the service gives up after its connection's timeout.
func TestServicePolicyTimeout(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.must(exitOK, h.repo("init")...)
	src := h.source(map[string]string{"a.txt": "alpha"})
	h.st.silent = true
	config := strings.Replace(h.serviceConfig(src, `,
  "prune": {"connection": {"address": "prune.example:9000", "timeout": "20ms"}, "keep_last": 1},
  "verify": {"schedule": {"every": "1h"}}`),
		`"address": "backup.example:9000"`, `"address": "backup.example:9000", "timeout": "20ms"`, 1)

	code, out, errOut := h.run("", "service", "--config", h.file("check.json", config, 0o600), "--check")
	if code != exitFailure || out != "" || strings.Count(errOut, context.DeadlineExceeded.Error()) != 2 {
		t.Errorf("--check = %d, stdout %q, stderr %q, want two timeouts", code, out, errOut)
	}

	removes := 0
	code, logs := h.serviceRunWith(config, func(_ int, log *logBuffer) bool {
		return log.count("run failed") > 0 && log.count("verify failed") > 0
	}, &removes, nil)
	if code != exitOK || removes != 0 {
		t.Fatalf("service = %d, %d removals, logs %v", code, removes, logs)
	}
	for _, r := range append(pick(logs, "run failed"), pick(logs, "verify failed")...) {
		if !strings.Contains(fmt.Sprint(r), context.DeadlineExceeded.Error()) {
			t.Errorf("a guard did not time out: %v", r)
		}
	}
}

func TestServiceVerify(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.must(exitOK, h.repo("init")...)
	src := h.source(map[string]string{"a.txt": "alpha"})
	h.must(exitOK, h.repo("backup", src)...)
	config := strings.Replace(h.serviceConfig(src, `, "verify": {"schedule": {"daily": "10:30"}}`),
		`"every": "1h"`, `"daily": "23:00"`, 1)

	// The first verify runs on a sound repository, the second on one with a
	// damaged pack, and the third cannot read the lifecycle policies. None of
	// them stops the service: the fourth runs again.
	verifies := 0
	code, logs := h.serviceRunWith(config, func(_ int, log *logBuffer) bool {
		n := log.count("verify finished") + log.count("verify failed")
		if n == verifies {
			return false // a backup
		}
		verifies = n
		switch n {
		case 1:
			h.damagePack()
		case 2:
			h.st.setPolicies(errors.New("connection reset"))
		case 3:
			h.st.setPolicies(nil)
		}
		return n == 4
	}, nil, nil)
	if code != exitOK || len(pick(logs, "service stopped")) != 1 {
		t.Fatalf("service = %d, logs %v", code, logs)
	}

	due := pick(logs, "next verify")
	if len(due) != 4 {
		t.Fatalf("verify due %d times, want 4: %v", len(due), due)
	}
	// The backup loop moves the same clock, so a day may pass between two due
	// times, but each is at the time of day and after the one before.
	last := ""
	for i, rec := range due {
		at := fmt.Sprint(rec["at"])
		if !strings.HasSuffix(at, "T10:30:00Z") || at <= last {
			t.Errorf("verify %d due at %s after %q, want a later day at 10:30", i+1, at, last)
		}
		last = at
	}
	finished := pick(logs, "verify finished")
	if len(finished) != 3 {
		t.Fatalf("finished verifies = %v", finished)
	}
	if r := finished[0]; r["level"] != "INFO" || r["problems"] != 0.0 || r["snapshots"].(float64) < 1 || r["duration"] == nil {
		t.Errorf("verify of a sound repository = %v", r)
	}
	problems := 0.0
	for _, r := range finished[1:] {
		if r["level"] != "ERROR" || r["problems"].(float64) < 1 {
			t.Errorf("verify of a damaged repository = %v", r)
		}
		problems += r["problems"].(float64)
	}
	lines := pick(logs, "verify problem")
	if float64(len(lines)) != problems {
		t.Errorf("%d problem lines, want %v", len(lines), problems)
	}
	for _, r := range lines {
		if r["level"] != "ERROR" || r["object"] == "" || r["error"] == "" {
			t.Errorf("problem line = %v", r)
		}
	}
	failed := pick(logs, "verify failed")
	if len(failed) != 1 || failed[0]["level"] != "ERROR" || !strings.Contains(fmt.Sprint(failed[0]["error"]), "connection reset") {
		t.Errorf("failed verifies = %v", failed)
	}
	if len(pick(logs, "run finished")) == 0 || len(pick(logs, "run failed")) != 0 {
		t.Errorf("the verifies stopped the backups: %v", logs)
	}
}

// TestServiceVerifyStopped has an index listing the verify cannot go on from.
// The check did not finish, so it failed, and its problem is still logged.
func TestServiceVerifyStopped(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.must(exitOK, h.repo("init")...)
	src := h.source(map[string]string{"a.txt": "alpha"})
	h.must(exitOK, h.repo("backup", src)...)
	h.st.Replace("hosts/a/index/stray", []byte("not an index"))
	config := strings.Replace(h.serviceConfig(src, `, "verify": {"schedule": {"daily": "10:30"}}`),
		`"every": "1h"`, `"daily": "23:00"`, 1)
	code, logs := h.serviceRunWith(config, func(_ int, log *logBuffer) bool {
		return log.count("verify finished")+log.count("verify failed") > 0
	}, nil, nil)
	if code != exitOK {
		t.Fatalf("service = %d, logs %v", code, logs)
	}
	failed, problems := pick(logs, "verify failed"), pick(logs, "verify problem")
	if len(failed) != 1 || failed[0]["level"] != "ERROR" || len(pick(logs, "verify finished")) != 0 {
		t.Errorf("a stopped verify: logs %v", logs)
	}
	if len(problems) != 1 || problems[0]["object"] != "hosts/a/index/stray" {
		t.Errorf("problems of a stopped verify = %v", problems)
	}
}

// damagePack overwrites one pack of the repository.
func (h *harness) damagePack() {
	h.t.Helper()
	for _, name := range h.names() {
		if strings.Contains(name, "/packs/") {
			h.st.Replace(name, []byte("not a pack"))
			return
		}
	}
	h.t.Error("no pack to damage")
}

// TestServiceVerifyOverlap has a backup, its prune and a verify due at the
// same times; serviceRunWith fails the test if two of them overlap.
func TestServiceVerifyOverlap(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.must(exitOK, h.repo("init")...)
	src := h.source(map[string]string{"a.txt": "alpha"})
	removes := 0
	config := h.serviceConfig(src, `, "prune": {"connection": {"address": "prune.example:9000"}, "keep_last": 1},
  "verify": {"schedule": {"every": "1h"}}`)
	code, logs := h.serviceRunWith(config, func(_ int, log *logBuffer) bool {
		return log.count("run finished") >= 2 && log.count("verify finished") >= 2
	}, &removes, nil)
	if code != exitOK || len(pick(logs, "run failed")) != 0 || len(pick(logs, "verify failed")) != 0 {
		t.Fatalf("service = %d, logs %v", code, logs)
	}
	for _, r := range pick(logs, "verify finished") {
		if r["problems"] != 0.0 {
			t.Errorf("a verify saw a half-written repository: %v", r)
		}
	}
}

func TestServiceVerifyShutdown(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.must(exitOK, h.repo("init")...)
	src := h.source(map[string]string{"a.txt": "alpha"})
	config := strings.Replace(h.serviceConfig(src, `, "verify": {"schedule": {"every": "1h"}}`),
		`"every": "1h"`, `"daily": "23:00"`, 1)

	// Only a verify lists the packs, so the stop comes in the middle of one.
	stopped := false
	code, logs := h.serviceRunWith(config, func(int, *logBuffer) bool { return false }, nil,
		func(cancel func(), prefix string) error {
			if !strings.Contains(prefix, "/packs/") {
				return nil
			}
			stopped = true
			cancel()
			return context.Canceled
		})
	if code != exitOK || !stopped {
		t.Fatalf("service = %d, stopped in a verify: %t, logs %v", code, stopped, logs)
	}
	if len(pick(logs, "verify canceled")) != 1 || len(pick(logs, "verify failed")) != 0 || len(pick(logs, "verify finished")) != 0 {
		t.Errorf("logs %v", logs)
	}
	if last := logs[len(logs)-1]; last["msg"] != "service stopped" {
		t.Errorf("the service logged %v after it stopped", last)
	}
}

func TestTurns(t *testing.T) {
	turn := make(turns, 1)
	ctx, cancel := context.WithCancel(context.Background())
	never := func() { t.Error("a job ran out of turn") }
	calls := 0
	turn.take(ctx, func() {
		calls++
		// The turn is taken, so a second job waits until its context ends.
		waiting := make(chan struct{})
		go func() {
			defer close(waiting)
			turn.take(ctx, never, never)
		}()
		cancel()
		<-waiting
	}, func() { calls++ })
	if calls != 2 {
		t.Errorf("%d calls, want the job and ran", calls)
	}
	turn.take(ctx, never, never) // the turn is free, but the context is done
	turn.take(context.Background(), func() { calls++ }, nil)
	if calls != 3 {
		t.Error("the turn was not given back")
	}
}

func TestSecretFileAccess(t *testing.T) {
	h := newHarness(t)
	if _, err := readSecretFile(h.dir); !errors.Is(err, errSecretMode) {
		t.Errorf("a directory = %v, want errSecretMode", err)
	}
	if _, err := openRestricted(filepath.Join(h.dir, "missing"), othersNone, errSecretMode); err == nil || errors.Is(err, errSecretMode) {
		t.Errorf("a missing file = %v", err)
	}
	f, err := openRestricted(h.pass, othersWrite, errConfigMode)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
}
