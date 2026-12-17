package main

// UI-triggered PostgreSQL backup (the run history included) with a size
// estimate and live progress. The sandbox root is NOT touched here — it is
// project files on disk (often ~100 GB) and is backed up separately
// (scripts/backup.sh, the compose `backup` profile). This covers the database
// half: the same dump scripts/restore.sh restores.
//
// Progress honesty: `pg_dump` reports no percentage, so the bar tracks the
// uncompressed byte volume the directory-format dump writes against the
// logical size pre-queried from PostgreSQL (sum(pg_table_size)). The dump runs
// uncompressed precisely so those two are commensurate (a compressed file's
// size has no known denominator), and the work directory is tar.gz'd into a
// compact artifact once the dump finishes. The bar is clamped below 100 while
// running and pinned to 100 on completion — a moving byte counter, table
// count, elapsed and ETA ride alongside so a long dump is never a silent wait.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"log/slog"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// backupManager owns the single running backup job and the on-disk backup
// root. Only one job runs at a time: two concurrent pg_dump/pg_restore against
// one database is needless load and a restore must not race a dump.
type backupManager struct {
	databaseURL string
	root        string // finished artifacts live here (…/<id>.tar.gz)
	work        string // in-progress pg_dump output dir
	ws          *workspace.Store
	log         *slog.Logger

	mu     sync.Mutex
	active *backupJob
}

func newBackupManager(databaseURL, root string, ws *workspace.Store, log *slog.Logger) *backupManager {
	work := filepath.Join(root, ".work")
	// Best-effort early check: the kernel runs unprivileged, so a backup dir it
	// cannot create (the classic bind-mount root:root) fails every job with
	// «permission denied». Surface it once at boot instead of at first use.
	if err := os.MkdirAll(root, 0o755); err != nil {
		log.Warn("backup: directory not writable — backups will fail until TEMPORALITY_BACKUP_DIR is writable by the kernel user", "dir", root, "error", err.Error())
	}
	return &backupManager{
		databaseURL: databaseURL,
		root:        root,
		work:        work,
		ws:          ws,
		log:         log,
	}
}

// backupJob is one running or finished dump. Mutable fields are guarded by mu;
// status() copies them out under the lock for the JSON endpoints.
type backupJob struct {
	mu sync.Mutex

	ID        string    `json:"id"`
	Op        string    `json:"op"`
	State     string    `json:"state"` // running | archiving | done | failed
	Phase     string    `json:"phase"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`

	EstimateBytes  int64 `json:"estimated_bytes"`
	BytesWritten   int64 `json:"bytes_written"`
	TotalRelations int   `json:"total_relations"`
	FilesDone      int   `json:"files_done"`

	File       string `json:"file,omitempty"`
	SizeBytes  int64  `json:"size_bytes,omitempty"`
	SizePretty string `json:"size_pretty,omitempty"`
	Error      string `json:"error,omitempty"`
}

// backupStatus is the wire shape of a job: the running progress fields plus
// the derived percent/ETA the bar renders.
type backupStatus struct {
	ID             string `json:"id"`
	Op             string `json:"op"`
	State          string `json:"state"`
	Phase          string `json:"phase"`
	StartedAt      string `json:"started_at"`
	EndedAt        string `json:"ended_at,omitempty"`
	Percent        int    `json:"percent"`
	BytesWritten   int64  `json:"bytes_written"`
	EstimatedBytes int64  `json:"estimated_bytes"`
	TotalRelations int    `json:"total_relations"`
	FilesDone      int    `json:"files_done"`
	ElapsedSeconds int64  `json:"elapsed_seconds"`
	ETASeconds     int64  `json:"eta_seconds,omitempty"`
	File           string `json:"file,omitempty"`
	SizeBytes      int64  `json:"size_bytes,omitempty"`
	SizePretty     string `json:"size_pretty,omitempty"`
	Error          string `json:"error,omitempty"`
}

func (j *backupJob) touch(fn func()) {
	j.mu.Lock()
	defer j.mu.Unlock()
	fn()
}

// status renders the job snapshot. now is injectable for tests.
func (j *backupJob) status(now time.Time) backupStatus {
	j.mu.Lock()
	defer j.mu.Unlock()
	st := backupStatus{
		ID:             j.ID,
		Op:             j.Op,
		State:          j.State,
		Phase:          j.Phase,
		StartedAt:      j.StartedAt.UTC().Format(time.RFC3339),
		BytesWritten:   j.BytesWritten,
		EstimatedBytes: j.EstimateBytes,
		TotalRelations: j.TotalRelations,
		FilesDone:      j.FilesDone,
		File:           j.File,
		SizeBytes:      j.SizeBytes,
		SizePretty:     j.SizePretty,
		Error:          j.Error,
	}
	if !j.EndedAt.IsZero() {
		st.EndedAt = j.EndedAt.UTC().Format(time.RFC3339)
	}
	elapsed := now.Sub(j.StartedAt)
	if elapsed < 0 {
		elapsed = 0
	}
	st.ElapsedSeconds = int64(elapsed.Seconds())
	if j.State == "done" {
		st.Percent = 100
	} else if j.EstimateBytes > 0 {
		// Backup: dump volume against the logical estimate. Never paint 100
		// before the artifact lands.
		pct := int(float64(j.BytesWritten) / float64(j.EstimateBytes) * 100)
		if pct < 0 {
			pct = 0
		}
		if pct > 99 {
			pct = 99
		}
		st.Percent = pct
		// ETA from observed throughput; only once there is real progress.
		if j.BytesWritten > 1<<20 && j.State == "running" && elapsed.Seconds() > 0 {
			rate := float64(j.BytesWritten) / elapsed.Seconds()
			if rate > 0 {
				remaining := float64(j.EstimateBytes-j.BytesWritten) / rate
				if remaining < 0 {
					remaining = 0
				}
				st.ETASeconds = int64(remaining)
			}
		}
	} else if j.TotalRelations > 0 {
		// Restore: relations processed against the total.
		pct := int(float64(j.FilesDone) / float64(j.TotalRelations) * 100)
		if pct < 0 {
			pct = 0
		}
		if pct > 99 {
			pct = 99
		}
		st.Percent = pct
	}
	return st
}

// backupSummary is the GET /v1/backup payload: the in-flight job (if any) plus
// the artifacts already on disk.
type backupSummary struct {
	Active  *backupStatus `json:"active"`
	Backups []backupFile  `json:"backups"`
}

// backupFile is one finished artifact in the root.
type backupFile struct {
	ID         string `json:"id"`
	File       string `json:"file"`
	SizeBytes  int64  `json:"size_bytes"`
	SizePretty string `json:"size_pretty"`
	CreatedAt  string `json:"created_at"`
}

// backupSize is the GET /v1/backup/size payload — what the operator sees before
// starting: total footprint, the uncompressed dump volume (progress
// denominator), and the heaviest tables.
type backupSize struct {
	DatabaseBytes  int64                    `json:"database_bytes"`
	DatabasePretty string                   `json:"database_pretty"`
	LogicalBytes   int64                    `json:"logical_bytes"`
	LogicalPretty  string                   `json:"logical_pretty"`
	Relations      int                      `json:"relations"`
	Top            []workspace.RelationSize `json:"top"`
}

// list scans the root for finished artifacts, newest first.
func (m *backupManager) list() []backupFile {
	entries, err := os.ReadDir(m.root)
	if err != nil {
		return nil
	}
	var out []backupFile
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".tar.gz") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".tar.gz")
		if !safeBackupID(id) {
			continue
		}
		out = append(out, backupFile{
			ID:         id,
			File:       e.Name(),
			SizeBytes:  info.Size(),
			SizePretty: humanBytes(info.Size()),
			CreatedAt:  info.ModTime().UTC().Format(time.RFC3339),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out
}

func (m *backupManager) activeStatus(now time.Time) *backupStatus {
	m.mu.Lock()
	job := m.active
	m.mu.Unlock()
	if job == nil {
		return nil
	}
	st := job.status(now)
	return &st
}

// start kicks off a backup. It refuses while another job is running. The job
// runs on its own goroutine; the HTTP handler returns 202 immediately.
func (m *backupManager) start(ctx context.Context) (*backupJob, error) {
	m.mu.Lock()
	if m.active != nil && m.active.State != "done" && m.active.State != "failed" {
		m.mu.Unlock()
		return nil, errors.New("a backup is already running")
	}

	estimate, err := m.ws.LogicalBytes(ctx)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	relations, err := m.ws.CountRelations(ctx)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}

	id := time.Now().UTC().Format("20060102-150405")
	job := &backupJob{
		ID:             id,
		Op:             "backup",
		State:          "running",
		Phase:          "dumping",
		StartedAt:      time.Now(),
		EstimateBytes:  estimate,
		TotalRelations: relations,
	}
	m.active = job
	m.mu.Unlock()

	go m.run(job)
	return job, nil
}

// run executes the dump pipeline: pg_dump -Fd (uncompressed, so the byte
// counter matches the estimate) into the work dir, then tar.gz the dir into
// the artifact and drop the uncompressed tree.
func (m *backupManager) run(job *backupJob) {
	ctx := context.Background()
	started := time.Now()

	outDir := filepath.Join(m.work, job.ID)
	if err := os.MkdirAll(m.work, 0o755); err != nil {
		m.fail(job, started, err)
		return
	}
	defer os.RemoveAll(outDir)

	// pg_dump -Fd writes one .dat per relation into outDir as it goes — the
	// directory's growing size is the progress signal.
	cmd := exec.CommandContext(ctx, "pg_dump",
		"--format=directory",
		"--no-owner", "--no-privileges",
		"--file="+outDir,
	)
	cmd.Env = pgEnv(m.databaseURL)
	stderrBuf := &syncBuffer{}
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		m.fail(job, started, fmt.Errorf("start pg_dump: %w", err))
		return
	}

	// Progress ticker: sample the work dir size + file count until the dump
	// exits. The dir includes the in-progress relation, so the bar moves inside
	// a single huge table (observation_events) instead of stalling on it.
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				written := dirSize(outDir)
				files := countDatFiles(outDir)
				job.touch(func() {
					job.BytesWritten = written
					job.FilesDone = files
				})
			}
		}
	}()

	waitErr := cmd.Wait()
	close(stop)
	wg.Wait()

	if waitErr != nil {
		msg := strings.TrimSpace(stderrBuf.String())
		if msg == "" {
			msg = waitErr.Error()
		}
		m.fail(job, started, fmt.Errorf("pg_dump failed: %s", msg))
		return
	}

	// Record the final dump size before archiving, so the bar reflects the full
	// volume even though the artifact is the compressed archive.
	written := dirSize(outDir)
	job.touch(func() {
		job.BytesWritten = written
		job.FilesDone = countDatFiles(outDir)
		job.Phase = "archiving"
	})

	archive := filepath.Join(m.root, job.ID+".tar.gz")
	tar := exec.CommandContext(ctx, "tar", "czf", archive, "-C", m.work, job.ID)
	tar.Stderr = &syncBuffer{}
	if err := tar.Run(); err != nil {
		m.fail(job, started, fmt.Errorf("archive: %w", err))
		return
	}

	info, err := os.Stat(archive)
	if err != nil {
		m.fail(job, started, err)
		return
	}

	end := time.Now()
	job.touch(func() {
		job.State = "done"
		job.Phase = "done"
		job.EndedAt = end
		job.File = filepath.Base(archive)
		job.SizeBytes = info.Size()
		job.SizePretty = humanBytes(info.Size())
	})
	m.rotate(ctx)
	m.log.Info("backup complete", "id", job.ID, "size", humanBytes(info.Size()), "elapsed_s", int(end.Sub(started).Seconds()))
}

func (m *backupManager) fail(job *backupJob, started time.Time, err error) {
	end := time.Now()
	job.touch(func() {
		job.State = "failed"
		job.Phase = "failed"
		job.EndedAt = end
		job.Error = err.Error()
	})
	m.log.Error("backup failed", "id", job.ID, "error", err.Error(), "elapsed_s", int(end.Sub(started).Seconds()))
}

// ── helpers ──────────────────────────────────────────────────────────────

// syncBuffer is a goroutine-safe io.Writer for subprocess stderr.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// dirSize sums every regular file under dir — the growing dump volume.
func dirSize(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// countDatFiles counts emitted relation data files (pg_dump -Fd writes <oid>.dat
// per relation, uncompressed). A coarse "tables done" signal beside the bytes.
func countDatFiles(dir string) int {
	n := 0
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if name == "toc.dat" {
			continue
		}
		if strings.HasSuffix(name, ".dat") || strings.HasSuffix(name, ".dat.gz") {
			n++
		}
	}
	return n
}

// pgEnv derives standard libpq PG* variables from the connection URL so the
// password never shows up in a process listing the way a --dbname=<url>
// argument would. Unparseable URLs fall back to a single PGDATABASE=URL, which
// libpq treats as a connstring.
func pgEnv(databaseURL string) []string {
	env := os.Environ()
	u, err := url.Parse(databaseURL)
	if err != nil || u.Host == "" {
		return append(env, "PGDATABASE="+databaseURL)
	}
	if u.User != nil {
		env = append(env, "PGUSER="+u.User.Username())
		if pw, ok := u.User.Password(); ok {
			env = append(env, "PGPASSWORD="+pw)
		}
	}
	host := u.Hostname()
	if host != "" {
		env = append(env, "PGHOST="+host)
	}
	if port := u.Port(); port != "" {
		env = append(env, "PGPORT="+port)
	}
	if name := strings.TrimPrefix(u.Path, "/"); name != "" {
		env = append(env, "PGDATABASE="+name)
	}
	switch u.Query().Get("sslmode") {
	case "":
	default:
		env = append(env, "PGSSLMODE="+u.Query().Get("sslmode"))
	}
	return env
}

// humanBytes renders a byte count the way the UI shows it (binary units).
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// ── HTTP routes ──────────────────────────────────────────────────────────

// ── restore ───────────────────────────────────────────────────────────

// startRestore swaps the whole database back to a stored artifact. It is
// destructive — the UI gates it behind an explicit confirmation and it is
// meant for a maintenance window: pg_restore --clean replaces tables while the
// kernel is live, so in-flight writes error out briefly and retry.
func (m *backupManager) startRestore(ctx context.Context, id string) (*backupJob, error) {
	if !safeBackupID(id) {
		return nil, errors.New("invalid backup id")
	}
	archive := filepath.Join(m.root, id+".tar.gz")
	if _, err := os.Stat(archive); err != nil {
		return nil, errors.New("backup not found")
	}
	relations, err := m.ws.CountRelations(ctx)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	if m.active != nil && m.active.State != "done" && m.active.State != "failed" {
		m.mu.Unlock()
		return nil, errors.New("a backup or restore is already running")
	}
	job := &backupJob{
		ID:             "restore-" + time.Now().UTC().Format("20060102-150405"),
		Op:             "restore",
		State:          "running",
		Phase:          "extracting",
		StartedAt:      time.Now(),
		TotalRelations: relations,
	}
	m.active = job
	m.mu.Unlock()
	go m.runRestore(job, id)
	return job, nil
}

func (m *backupManager) runRestore(job *backupJob, sourceID string) {
	ctx := context.Background()
	started := time.Now()
	archive := filepath.Join(m.root, sourceID+".tar.gz")

	extractDir := filepath.Join(m.work, job.ID)
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		m.fail(job, started, err)
		return
	}
	defer os.RemoveAll(extractDir)
	tar := exec.CommandContext(ctx, "tar", "xzf", archive, "-C", extractDir)
	tar.Stderr = &syncBuffer{}
	if err := tar.Run(); err != nil {
		m.fail(job, started, fmt.Errorf("extract: %w", err))
		return
	}
	dumpDir := filepath.Join(extractDir, sourceID)

	job.touch(func() { job.Phase = "restoring" })
	counter := &restoreCounter{bump: func(n int) {
		job.touch(func() { job.FilesDone = n })
	}}
	cmd := exec.CommandContext(ctx, "pg_restore",
		"--clean", "--if-exists", "--no-owner", "--no-privileges",
		"--verbose", dumpDir,
	)
	cmd.Env = pgEnv(m.databaseURL)
	cmd.Stdout = counter
	stderrBuf := &syncBuffer{}
	cmd.Stderr = stderrBuf
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderrBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		m.fail(job, started, fmt.Errorf("pg_restore failed: %s", msg))
		return
	}

	end := time.Now()
	job.touch(func() {
		job.State = "done"
		job.Phase = "done"
		job.EndedAt = end
		job.FilesDone = job.TotalRelations
	})
	m.log.Info("restore complete", "id", job.ID, "source", sourceID, "elapsed_s", int(end.Sub(started).Seconds()))
}

// restoreCounter counts pg_restore's per-object "restoring …" lines so the
// restore bar advances relation by relation. Best-effort: if the format
// drifts, the bar only reaches 100 on completion.
type restoreCounter struct {
	mu   sync.Mutex
	n    int
	bump func(int)
}

func (c *restoreCounter) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.n += strings.Count(string(p), "restoring ") + strings.Count(string(p), "COPY ")
	n := c.n
	c.mu.Unlock()
	if c.bump != nil {
		c.bump(n)
	}
	return len(p), nil
}

// ── retention + schedule ───────────────────────────────────────────────

const (
	settingBackupSchedule  = "backup.schedule"  // "HH:MM" UTC, empty = off
	settingBackupRetention = "backup.retention" // keep N artifacts
	settingBackupLastRun   = "backup.last_run"  // YYYY-MM-DD, crash-safe day guard
)

// backupSchedule is the GET/PUT /v1/backup/schedule payload.
type backupSchedule struct {
	Enabled   bool   `json:"enabled"`
	Time      string `json:"time"` // HH:MM, UTC
	Retention int    `json:"retention"`
}

func (m *backupManager) schedule(ctx context.Context) backupSchedule {
	s := backupSchedule{Retention: 14}
	if raw, err := m.ws.GetSetting(ctx, settingBackupSchedule); err == nil {
		s.Time = strings.TrimSpace(raw)
	}
	s.Enabled = s.Time != ""
	if raw, err := m.ws.GetSetting(ctx, settingBackupRetention); err == nil {
		if n, perr := strconv.Atoi(strings.TrimSpace(raw)); perr == nil && n > 0 {
			s.Retention = n
		}
	}
	return s
}

func (m *backupManager) saveSchedule(ctx context.Context, s backupSchedule) error {
	if s.Enabled {
		if _, err := time.Parse("15:04", s.Time); err != nil {
			return fmt.Errorf("invalid time %q — expected HH:MM", s.Time)
		}
		if err := m.ws.SetSetting(ctx, settingBackupSchedule, s.Time); err != nil {
			return err
		}
	} else if err := m.ws.DeleteSetting(ctx, settingBackupSchedule); err != nil {
		return err
	}
	if s.Retention <= 0 {
		s.Retention = 14
	}
	return m.ws.SetSetting(ctx, settingBackupRetention, strconv.Itoa(s.Retention))
}

// rotate prunes the oldest artifacts beyond the configured retention (the
// listing is newest-first, so everything past index keep is disposable).
func (m *backupManager) rotate(ctx context.Context) {
	keep := 14
	if raw, err := m.ws.GetSetting(ctx, settingBackupRetention); err == nil {
		if n, perr := strconv.Atoi(strings.TrimSpace(raw)); perr == nil && n > 0 {
			keep = n
		}
	}
	for _, f := range m.list()[keep:] {
		_ = os.Remove(filepath.Join(m.root, f.File))
	}
}

// startBackupScheduler runs one automatic backup per day at the configured
// UTC time, then rotation applies. The day guard lives in settings so a kernel
// restart does not re-trigger the same day's run.
func (m *backupManager) startBackupScheduler(ctx context.Context, log *slog.Logger) {
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			sched := m.schedule(ctx)
			if !sched.Enabled {
				continue
			}
			now := time.Now().UTC()
			due, err := schedDue(sched.Time, now)
			if err != nil || !due {
				continue
			}
			today := now.Format("2006-01-02")
			if last, lerr := m.ws.GetSetting(ctx, settingBackupLastRun); lerr == nil && strings.TrimSpace(last) == today {
				continue
			}
			log.Info("scheduled backup starting", "time_utc", sched.Time)
			if _, serr := m.start(ctx); serr != nil {
				log.Error("scheduled backup failed to start", "error", serr.Error())
				continue
			}
			_ = m.ws.SetSetting(ctx, settingBackupLastRun, today)
		}
	}()
}

// schedDue reports whether today's "HH:MM" (UTC) slot has been reached. It is
// ">=" (not exact-minute equality) so a jittery ticker never misses the slot;
// the caller's once-per-day guard keeps it to a single run.
func schedDue(at string, now time.Time) (bool, error) {
	t, err := time.Parse("15:04", at)
	if err != nil {
		return false, err
	}
	now = now.UTC()
	scheduled := time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), 0, 0, time.UTC)
	return !now.Before(scheduled), nil
}

// registerBackupRoutes mounts the backup surface. Everything is RoleAdmin: a
// dump is a full copy of the database (secrets metadata, transcripts, the
// works) and must not be readable or triggerable by a lower role.
func registerBackupRoutes(mux *http.ServeMux, gate *controlplane.Gate, m *backupManager) {
	mux.HandleFunc("GET /v1/backup/size", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		ctx := r.Context()
		dbSize, err := m.ws.DatabaseSize(ctx)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		logical, err := m.ws.LogicalBytes(ctx)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		relations, err := m.ws.CountRelations(ctx)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		top, err := m.ws.TopRelations(ctx, 10)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		if top == nil {
			top = []workspace.RelationSize{}
		}
		writeJSON(w, 200, backupSize{
			DatabaseBytes:  dbSize.Bytes,
			DatabasePretty: dbSize.Pretty,
			LogicalBytes:   logical,
			LogicalPretty:  humanBytes(logical),
			Relations:      relations,
			Top:            top,
		})
	})

	mux.HandleFunc("GET /v1/backup", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		backups := m.list()
		if backups == nil {
			backups = []backupFile{}
		}
		writeJSON(w, 200, backupSummary{Active: m.activeStatus(time.Now()), Backups: backups})
	})

	mux.HandleFunc("POST /v1/backup", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		job, err := m.start(r.Context())
		if err != nil {
			writeError(w, 409, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"id": job.ID, "status": "started"})
	})

	mux.HandleFunc("GET /v1/backup/{id}/download", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		id := r.PathValue("id")
		if !safeBackupID(id) {
			writeError(w, 400, errors.New("invalid backup id"))
			return
		}
		path := filepath.Join(m.root, id+".tar.gz")
		f, err := os.Open(path)
		if err != nil {
			writeError(w, 404, errors.New("backup not found"))
			return
		}
		defer f.Close()
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", id+".tar.gz"))
		if info, err := f.Stat(); err == nil {
			w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
		}
		_, _ = io.Copy(w, f)
	})

	// Restore is destructive: the caller must echo the backup id to confirm,
	// and the UI frames it as a maintenance-window operation.
	mux.HandleFunc("POST /v1/backup/{id}/restore", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		id := r.PathValue("id")
		if !safeBackupID(id) {
			writeError(w, 400, errors.New("invalid backup id"))
			return
		}
		var body struct {
			Confirm string `json:"confirm"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Confirm != id {
			writeError(w, 422, errors.New(`restore requires {"confirm":"<backup id>"} matching the target`))
			return
		}
		job, err := m.startRestore(r.Context(), id)
		if err != nil {
			writeError(w, 409, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"id": job.ID, "status": "restore_started"})
	})

	mux.HandleFunc("GET /v1/backup/schedule", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		writeJSON(w, 200, m.schedule(r.Context()))
	})

	mux.HandleFunc("PUT /v1/backup/schedule", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		var body backupSchedule
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, 400, err)
			return
		}
		if err := m.saveSchedule(r.Context(), body); err != nil {
			writeError(w, 422, err)
			return
		}
		writeJSON(w, 200, m.schedule(r.Context()))
	})
}

// safeBackupID accepts only the timestamp ids this manager mints
// (YYYYMMDD-HHMMSS). Parsing as that exact layout doubles as the path-traversal
// guard (no "/", no "..", no foreign prefixes) and keeps the compose `backup`
// service's differently-named archives (db-*, sandbox-*) out of the listing.
func safeBackupID(id string) bool {
	_, err := time.Parse("20060102-150405", id)
	return err == nil
}
