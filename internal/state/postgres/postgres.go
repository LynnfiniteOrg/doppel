package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
	"github.com/LynnfiniteOrg/doppel/internal/envvars"
	"github.com/LynnfiniteOrg/doppel/internal/proc"
	"github.com/LynnfiniteOrg/doppel/internal/state"
)

const User = "doppel"

type State struct {
	Database string

	Env []string
}

func BinDir() (string, error) {
	if dir := os.Getenv("DOPPEL_PG_BIN"); dir != "" {
		return dir, nil
	}
	if path, err := exec.LookPath("initdb"); err == nil {
		return filepath.Dir(path), nil
	}
	var candidates []string
	for _, pattern := range []string{
		"/opt/homebrew/opt/postgresql@*/bin",
		"/usr/local/opt/postgresql@*/bin",
		"/usr/lib/postgresql/*/bin",
		"/usr/pgsql-*/bin",
	} {
		matches, _ := filepath.Glob(pattern)
		candidates = append(candidates, matches...)
	}

	sort.Slice(candidates, func(i, j int) bool { return version(candidates[i]) > version(candidates[j]) })
	for _, dir := range candidates {
		if _, err := os.Stat(filepath.Join(dir, exe("initdb"))); err == nil {
			return dir, nil
		}
	}
	return "", errors.New("postgres: can't find initdb; install Postgres or set DOPPEL_PG_BIN to its bin directory")
}

func version(dir string) int {
	digits := ""
	for _, r := range filepath.Base(filepath.Dir(dir)) {
		if r >= '0' && r <= '9' {
			digits += string(r)
		}
	}
	n, _ := strconv.Atoi(digits)
	return n
}

func exe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func run(ctx context.Context, log io.Writer, name string, args ...string) error {
	bin, err := BinDir()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, filepath.Join(bin, exe(name)), args...)
	var out bytes.Buffer
	cmd.Stdout = io.MultiWriter(&out, log)
	cmd.Stderr = cmd.Stdout
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w: %s", name, err, bytes.TrimSpace(out.Bytes()))
	}
	return nil
}

var disposableSettings = []string{
	"-c", "fsync=off",
	"-c", "synchronous_commit=off",
	"-c", "full_page_writes=off",
	"-c", "wal_init_zero=off",
	"-c", "wal_recycle=off",
	"-c", "autovacuum=off",
	"-c", "shared_buffers=32MB",
	"-c", "jit=off",
	"-c", "bgwriter_lru_maxpages=0",
	"-c", "checkpoint_timeout=1h",
	"-c", "synchronize_seqscans=off",
}

func isWALSegmentName(name string) bool {
	if len(name) != 24 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'F') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func walSegmentBytes(dir string) int64 {
	entries, err := os.ReadDir(filepath.Join(dir, "pg_wal"))
	if err != nil {
		return 0
	}
	for _, e := range entries {
		if !isWALSegmentName(e.Name()) || e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		return info.Size()
	}
	return 0
}

func startSettings(dir string) []string {
	settings := make([]string, 0, len(disposableSettings)+2)
	settings = append(settings, disposableSettings...)
	if walSegmentBytes(dir) == 1<<20 {
		settings = append(settings, "-c", "min_wal_size=2MB")
	}
	return settings
}

func (s State) Init(ctx context.Context, dir string, log io.Writer) error {
	bin, err := BinDir()
	if err != nil {
		return err
	}
	return s.initFromTemplate(ctx, bin, dir, log)
}

func (s State) initDBDirect(ctx context.Context, bin, dir string, log io.Writer) error {
	initArgs := append([]string{"-D", dir}, initdbBaseArgs()...)
	cmdInit := exec.CommandContext(ctx, filepath.Join(bin, exe("initdb")), initArgs...)
	env := s.Env
	if env == nil {
		env = os.Environ()
	}
	cmdInit.Env = ensureMacOSLocale(runtime.GOOS, env)
	var initOut bytes.Buffer
	cmdInit.Stdout = io.MultiWriter(&initOut, log)
	cmdInit.Stderr = cmdInit.Stdout
	if err := cmdInit.Run(); err != nil {
		return fmt.Errorf("initdb: %w: %s", err, bytes.TrimSpace(initOut.Bytes()))
	}
	args := append([]string{"--single", "-D", dir, "-E", "-j", "-c", "exit_on_error=on"}, startSettings(dir)...)
	args = append(args, "postgres")
	cmd := exec.CommandContext(ctx, filepath.Join(bin, exe("postgres")), args...)
	cmd.Env = ensureMacOSLocale(runtime.GOOS, env)
	cmd.Stdin = strings.NewReader("CREATE DATABASE " + pgx.Identifier{s.Database}.Sanitize() + ";\n")
	var out bytes.Buffer
	cmd.Stdout = io.MultiWriter(&out, log)
	cmd.Stderr = cmd.Stdout
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("postgres --single: %w: %s", err, bytes.TrimSpace(out.Bytes()))
	}
	return nil
}

type copyReadMode uint8

const (
	ordinaryRead copyReadMode = iota
	verifiedOnly
	verifyOrRead
)

func (s State) DumpReadOnly(ctx context.Context, dir string, log io.Writer) ([]state.Table, error) {
	tables, _, err := s.dumpCopy(ctx, dir, log, ordinaryRead)
	return tables, err
}

func (s State) CaptureSnapshotCopy(ctx context.Context, dir string) ([]state.Table, bool) {
	tables, verified, err := s.dumpCopy(ctx, dir, io.Discard, verifiedOnly)
	return tables, verified && err == nil
}

func (s State) DumpComparisonCopy(ctx context.Context, dir string) ([]state.Table, bool, error) {
	return s.dumpCopy(ctx, dir, io.Discard, verifyOrRead)
}

func (s State) dumpCopy(ctx context.Context, dir string, log io.Writer, mode copyReadMode) ([]state.Table, bool, error) {
	tmp, err := os.MkdirTemp("", "doppel-dump-")
	if err != nil {
		return nil, false, err
	}
	defer os.RemoveAll(tmp)
	work := filepath.Join(tmp, "state")
	if _, err := clone.DirWithOptions(dir, work, clone.Options{Skip: state.SkipPostgresTransient, PerDirectory: true}); err != nil {
		return nil, false, err
	}
	running, err := s.Start(ctx, work, log)
	if err != nil {
		return nil, false, err
	}
	srv := running.(*server)
	if mode != ordinaryRead {
		tables, xmax, ok := srv.captureLiveDump(ctx)
		if ok || mode == verifiedOnly {
			tables, verified, err := srv.stopAfterCapture(tables, xmax, ok)
			if mode == verifyOrRead && !verified && err == nil {
				return s.dumpCopy(ctx, dir, log, ordinaryRead)
			}
			return tables, verified, err
		}
	}
	tables, err := running.Dump(ctx)
	if serr := srv.stopImmediate(); err == nil && serr != nil {
		err = fmt.Errorf("stop: %w", serr)
	}
	return tables, false, err
}

const maxConfHashBytes = 1 << 20

type confSnapshot struct {
	confPresent  bool
	confHash     [32]byte
	autoPresent  bool
	autoHash     [32]byte
	hbaPresent   bool
	hbaHash      [32]byte
	identPresent bool
	identHash    [32]byte
	valid        bool
}

func hasIncludeDirective(b []byte, authKind string) bool {
	for _, line := range bytes.Split(b, []byte{'\n'}) {
		s := strings.TrimLeft(string(line), " \t\r")
		if s == "" || s[0] == '#' {
			continue
		}
		trimmedRight := strings.TrimRight(s, "\r")
		if strings.HasSuffix(trimmedRight, `\`) {
			return true
		}
		if authKind != "" {
			if strings.ContainsAny(trimmedRight, `@"'\,`) {
				return true
			}
			fields := strings.Fields(trimmedRight)
			if len(fields) == 0 {
				continue
			}
			first := fields[0]
			if authKind == "hba" {
				switch first {
				case "local", "host", "hostssl", "hostnossl", "hostgssenc", "hostnogssenc":
					continue
				default:
					return true
				}
			}
			lower := strings.ToLower(first)
			if lower == "include" || lower == "include_if_exists" || lower == "include_dir" {
				return true
			}
			continue
		}
		lower := strings.ToLower(trimmedRight)
		unquoted := strings.TrimLeft(lower, `"'`)
		for _, candidate := range []string{lower, unquoted} {
			for _, kw := range []string{"include_if_exists", "include_dir", "include"} {
				if strings.HasPrefix(candidate, kw) {
					if len(candidate) == len(kw) {
						return true
					}
					switch candidate[len(kw)] {
					case ' ', '\t', '\r', '=', '\'', '"':
						return true
					}
				}
			}
		}
	}
	return false
}

func readConfSnapshot(dir string) confSnapshot {
	var snap confSnapshot
	hashFile := func(name, authKind string) (present bool, sum [32]byte, ok bool) {
		path := filepath.Join(dir, name)
		linfo, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return false, sum, true
		}
		if err != nil || !linfo.Mode().IsRegular() || linfo.Size() > maxConfHashBytes {
			return false, sum, false
		}
		f, err := openRegularReadOnly(path)
		if err != nil {
			return false, sum, false
		}
		defer f.Close()
		finfo, err := f.Stat()
		if err != nil || !finfo.Mode().IsRegular() || finfo.Size() > maxConfHashBytes {
			return false, sum, false
		}
		b, err := io.ReadAll(io.LimitReader(f, maxConfHashBytes+1))
		if err != nil || len(b) > maxConfHashBytes {
			return false, sum, false
		}
		if hasIncludeDirective(b, authKind) {
			return false, sum, false
		}
		return true, sha256.Sum256(b), true
	}
	var ok1, ok2, ok3, ok4 bool
	snap.confPresent, snap.confHash, ok1 = hashFile("postgresql.conf", "")
	snap.autoPresent, snap.autoHash, ok2 = hashFile("postgresql.auto.conf", "")
	snap.hbaPresent, snap.hbaHash, ok3 = hashFile("pg_hba.conf", "hba")
	snap.identPresent, snap.identHash, ok4 = hashFile("pg_ident.conf", "ident")
	snap.valid = ok1 && ok2 && ok3 && ok4
	return snap
}

func sameRegularPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ra, err := filepath.EvalSymlinks(a)
	if err != nil {
		return false
	}
	rb, err := filepath.EvalSymlinks(b)
	if err != nil {
		return false
	}
	ra = filepath.Clean(ra)
	rb = filepath.Clean(rb)
	if runtime.GOOS == "windows" {
		if !strings.EqualFold(ra, rb) {
			return false
		}
	} else if ra != rb {
		return false
	}
	ai, err := os.Lstat(ra)
	if err != nil || !ai.Mode().IsRegular() {
		return false
	}
	bi, err := os.Lstat(rb)
	if err != nil || !bi.Mode().IsRegular() {
		return false
	}
	return os.SameFile(ai, bi)
}

func (s State) Start(ctx context.Context, dir string, log io.Writer) (state.Running, error) {
	running, wait, err := s.StartPending(ctx, dir, log)
	if err != nil {
		return nil, err
	}
	if err := wait(); err != nil {
		return nil, err
	}
	return running, nil
}

func (s State) StartPending(ctx context.Context, dir string, log io.Writer) (state.Running, func() error, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	bin, err := BinDir()
	if err != nil {
		return nil, nil, err
	}
	port, release, err := proc.ReservePort()
	if err != nil {
		return nil, nil, err
	}
	env := s.Env
	if env == nil {
		env = os.Environ()
	}
	env = ensureMacOSLocale(runtime.GOOS, env)
	logFile, err := os.OpenFile(filepath.Join(filepath.Dir(dir), "postgres.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		release()
		return nil, nil, err
	}
	initialConf := readConfSnapshot(dir)
	argv := append([]string{
		filepath.Join(bin, exe("postgres")), "-D", dir, "-p", strconv.Itoa(port),
		"-c", "listen_addresses=127.0.0.1",
		"-c", "unix_socket_directories=",
	}, startSettings(dir)...)
	p, err := proc.Start(argv, dir, env, logFile, nil)
	if err != nil {
		logFile.Close()
		release()
		return nil, nil, err
	}
	srv := &server{dir: dir, port: port, database: s.Database, process: p, logFile: logFile, release: release, startConf: initialConf}
	start := time.Now()
	wait := sync.OnceValue(func() error { return srv.waitReady(ctx, start) })
	return srv, wait, nil
}

func (srv *server) waitReady(ctx context.Context, start time.Time) error {
	p, dir := srv.process, srv.dir
	deadline := start.Add(30 * time.Second)
	poll := time.Millisecond
	probe := false
	for {
		var err error
		if !probe {
			probe = time.Since(start) >= 150*time.Millisecond || postmasterReady(dir, p.Pid())
		}
		if probe {
			conn, cerr := srv.connect(ctx, "postgres")
			if cerr == nil {
				stamp, qerr := readServerSettingsStamp(ctx, conn)
				conn.Close(ctx)
				if ctx.Err() != nil {
					_ = srv.Stop()
					return ctx.Err()
				}
				if qerr == nil {
					srv.startConfLoadTime = stamp.loadTime
					srv.startSettingsHash = stamp.settingsHash
					srv.hasEventTriggersGUC = stamp.hasEventTriggersGUC
					if !sameRegularPath(stamp.configFile, filepath.Join(dir, "postgresql.conf")) ||
						!sameRegularPath(stamp.hbaFile, filepath.Join(dir, "pg_hba.conf")) ||
						!sameRegularPath(stamp.identFile, filepath.Join(dir, "pg_ident.conf")) {
						srv.startConf.valid = false
					}
				}
				return nil
			}
			err = cerr
		}
		select {
		case <-p.Done():
			_ = srv.Stop()
			tail, _ := os.ReadFile(srv.logFile.Name())
			return fmt.Errorf("postgres exited while starting: %s", lastLines(tail, 10))
		case <-ctx.Done():
			_ = srv.Stop()
			return ctx.Err()
		default:
		}
		if time.Now().After(deadline) {
			_ = srv.Stop()
			return fmt.Errorf("postgres did not accept connections within 30s: %w", err)
		}
		select {
		case <-p.Done():
		case <-ctx.Done():
			_ = srv.Stop()
			return ctx.Err()
		case <-time.After(poll):
		}
		if probe {
			poll = min(poll+2*time.Millisecond, 15*time.Millisecond)
		}
	}
}

func postmasterReady(dir string, pid int) bool {
	f, err := openRegularReadOnly(filepath.Join(dir, "postmaster.pid"))
	if err != nil {
		return false
	}
	defer f.Close()
	var buf [4096]byte
	n, _ := f.Read(buf[:])
	lines := bytes.SplitN(buf[:n], []byte{'\n'}, 9)
	return len(lines) >= 8 && string(bytes.TrimSpace(lines[0])) == strconv.Itoa(pid) &&
		string(bytes.TrimSpace(lines[7])) == "ready"
}

func ensureMacOSLocale(goos string, env []string) []string {
	if goos != "darwin" {
		return env
	}
	for _, kv := range env {
		for _, name := range []string{"LC_ALL=", "LANG="} {
			if len(kv) > len(name) && kv[:len(name)] == name {
				return env
			}
		}
	}
	return append(env[:len(env):len(env)], "LC_ALL=en_US.UTF-8")
}

func lastLines(b []byte, n int) string {
	lines := bytes.Split(bytes.TrimSpace(b), []byte("\n"))
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return string(bytes.Join(lines, []byte("\n")))
}

var beforeStopHook func(captured bool)

type server struct {
	dir                 string
	port                int
	database            string
	process             *proc.Process
	logFile             *os.File
	release             func()
	startConf           confSnapshot
	startConfLoadTime   string
	startSettingsHash   string
	hasEventTriggersGUC bool
	predMu              sync.Mutex
	predIdle            []*pgx.Conn
	predActive          map[uint64]context.CancelFunc
	predNextID          uint64
	predEpoch           uint64
	predClosed          bool
	predDrained         chan struct{}
}

func (s *server) url(database string) string {
	return fmt.Sprintf("postgres://%s@127.0.0.1:%d/%s?sslmode=disable", User, s.port, database)
}

func (s *server) connect(ctx context.Context, database string) (*pgx.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return pgx.Connect(ctx, s.url(database))
}

func (s *server) connectNoEventTriggers(ctx context.Context, database string) (*pgx.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cfg, err := pgx.ParseConfig(s.url(database))
	if err != nil {
		return nil, err
	}
	cfg.RuntimeParams["search_path"] = "pg_catalog"
	cfg.RuntimeParams["default_transaction_read_only"] = "on"
	if s.hasEventTriggersGUC {
		cfg.RuntimeParams["event_triggers"] = "off"
	}
	return pgx.ConnectConfig(ctx, cfg)
}

func (s *server) Env() map[string]string {
	return map[string]string{
		envvars.StateDir:    s.dir,
		envvars.DatabaseURL: s.url(s.database),
		envvars.PGHost:      "127.0.0.1",
		envvars.PGPort:      strconv.Itoa(s.port),
		envvars.PGUser:      User,
		envvars.PGDatabase:  s.database,
	}
}

func (s *server) exited() bool {
	if s.process == nil {
		return false
	}
	select {
	case <-s.process.Done():
		return true
	default:
		return false
	}
}
func (s *server) closePredConn() {
	s.drainPredConns(false)
}

func (s *server) shutdownPredConns() {
	s.drainPredConns(true)
}

func (s *server) drainPredConns(closing bool) {
	s.predMu.Lock()
	if closing {
		s.predClosed = true
	}
	s.predEpoch++
	idle := s.predIdle
	s.predIdle = nil
	cancels := make([]context.CancelFunc, 0, len(s.predActive))
	for _, cancel := range s.predActive {
		cancels = append(cancels, cancel)
	}
	var drained chan struct{}
	if len(s.predActive) > 0 {
		if s.predDrained == nil {
			s.predDrained = make(chan struct{})
		}
		drained = s.predDrained
	}
	s.predMu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
	for _, conn := range idle {
		cctx, ccancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = conn.Close(cctx)
		ccancel()
	}
	if drained != nil {
		t := time.NewTimer(2 * time.Second)
		defer t.Stop()
		select {
		case <-drained:
		case <-t.C:
		}
	}
}

func (s *server) Stop() error {
	s.shutdownPredConns()
	defer s.release()
	defer s.logFile.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var err error
	if !s.exited() {
		err = signalFast(ctx, s.process.Pid())
		if err != nil {
			if s.exited() {
				err = nil
			} else {
				err = run(ctx, io.Discard, "pg_ctl", "-D", s.dir, "stop", "-m", "fast", "-W")
				if err != nil && s.exited() {
					err = nil
				}
			}
		}
	}
	if err == nil {
		select {
		case <-s.process.Done():
		case <-ctx.Done():
			err = errors.New("postgres did not stop within 60s")
		}
	}
	s.process.Stop(10 * time.Second)
	if err == nil {
		code, werr := s.process.Wait()
		if werr != nil {
			err = fmt.Errorf("postgres exit: %w", werr)
		} else if code != 0 {
			err = fmt.Errorf("postgres exited with status %d", code)
		}
	}
	pidFile := filepath.Join(s.dir, "postmaster.pid")
	if err == nil {
		deadline := time.Now().Add(500 * time.Millisecond)
		for {
			_, serr := os.Stat(pidFile)
			if errors.Is(serr, os.ErrNotExist) {
				break
			}
			if runtime.GOOS != "windows" || !time.Now().Before(deadline) {
				err = errors.New("postgres left postmaster.pid behind after stop")
				break
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	return err
}

func (s *server) stopImmediate() error {
	s.shutdownPredConns()
	defer s.release()
	defer s.logFile.Close()
	var err error
	if runtime.GOOS != "windows" && !s.exited() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err = signalImmediate(ctx, s.process.Pid())
		if err != nil {
			if s.exited() {
				err = nil
			} else {
				err = run(ctx, io.Discard, "pg_ctl", "-D", s.dir, "stop", "-m", "immediate", "-W")
				if err != nil && s.exited() {
					err = nil
				}
			}
		}
		if err == nil {
			select {
			case <-s.process.Done():
			case <-ctx.Done():
				err = errors.New("postgres did not stop immediately within 30s")
			}
		}
	}
	s.process.Stop(10 * time.Second)
	if runtime.GOOS == "windows" {
		archiveStatus := filepath.Join(s.dir, "pg_wal", "archive_status")
		probe := archiveStatus + ".closing"
		for deadline := time.Now().Add(500 * time.Millisecond); time.Now().Before(deadline); {
			rerr := os.Rename(archiveStatus, probe)
			if rerr == nil {
				_ = os.Rename(probe, archiveStatus)
				break
			}
			if errors.Is(rerr, os.ErrNotExist) {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	return err
}

const dumpBatchSize = 32

const dumpDecodeChunkBytes = 64 * 1024

func quiesce(ctx context.Context, conn *pgx.Conn) (bool, error) {
	qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var nonClientSince time.Time
	for {
		rows, err := conn.Query(qctx, `
			SELECT pg_catalog.pg_terminate_backend(pid)
			FROM pg_catalog.pg_stat_activity
			WHERE pid <> pg_catalog.pg_backend_pid()
			  AND backend_type = 'client backend'`)
		var remaining int
		if err == nil {
			for rows.Next() {
				remaining++
			}
			err = rows.Err()
			rows.Close()
		}
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				return false, nil
			}
			return false, err
		}
		var nonClient int
		err = conn.QueryRow(qctx, `
			SELECT pg_catalog.count(*)
			FROM pg_catalog.pg_stat_activity
			WHERE pid <> pg_catalog.pg_backend_pid()
			  AND datname IS NOT NULL
			  AND backend_type <> 'client backend'`).Scan(&nonClient)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				return false, nil
			}
			return false, err
		}
		if remaining == 0 && nonClient == 0 {
			return true, nil
		}
		if nonClient > 0 {
			if nonClientSince.IsZero() {
				nonClientSince = time.Now()
			} else if time.Since(nonClientSince) >= 200*time.Millisecond {
				return false, nil
			}
		} else {
			nonClientSince = time.Time{}
		}
		select {
		case <-qctx.Done():
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			return false, nil
		case <-time.After(5 * time.Millisecond):
		}
	}
}

type serverSettingsStamp struct {
	loadTime            string
	settingsHash        string
	hasEventTriggersGUC bool
	restartMismatch     bool
	configFile          string
	hbaFile             string
	identFile           string
}

func readServerSettingsStamp(ctx context.Context, conn *pgx.Conn) (serverSettingsStamp, error) {
	var st serverSettingsStamp
	err := conn.QueryRow(ctx, `
		SELECT COALESCE(pg_catalog.pg_conf_load_time()::pg_catalog.text, ''),
		       COALESCE(pg_catalog.md5(pg_catalog.string_agg(
		           name || '=' || COALESCE(setting, '') || '|' ||
		           COALESCE(source, '') || '|' ||
		           COALESCE(sourcefile, '') || '|' ||
		           COALESCE(sourceline::pg_catalog.text, ''),
		           E'\n' ORDER BY name
		       ) FILTER (
		           WHERE name NOT IN ('event_triggers', 'search_path', 'default_transaction_read_only', 'transaction_read_only')
		             AND source NOT IN ('session', 'client', 'database', 'user', 'database user')
		       )), ''),
		       COALESCE(pg_catalog.bool_or(name = 'event_triggers'), false),
		       COALESCE(pg_catalog.bool_or(
		           (pending_restart AND source <> 'command line')
		           OR (sourcefile IS NOT NULL AND sourcefile IS DISTINCT FROM pg_catalog.current_setting('config_file'))
		       ), false),
		       pg_catalog.current_setting('config_file'),
		       pg_catalog.current_setting('hba_file'),
		       pg_catalog.current_setting('ident_file')
		FROM pg_catalog.pg_settings`).Scan(
		&st.loadTime, &st.settingsHash, &st.hasEventTriggersGUC, &st.restartMismatch, &st.configFile, &st.hbaFile, &st.identFile)
	return st, err
}

func (s *server) configMatchesRestart(ctx context.Context, conn *pgx.Conn) (bool, error) {
	if !s.startConf.valid || s.startSettingsHash == "" {
		return false, nil
	}
	nowConf := readConfSnapshot(s.dir)
	if !nowConf.valid || nowConf != s.startConf {
		return false, nil
	}
	stamp, err := readServerSettingsStamp(ctx, conn)
	if err != nil {
		return false, err
	}
	return stamp.loadTime == s.startConfLoadTime && stamp.settingsHash == s.startSettingsHash && !stamp.restartMismatch, nil
}

type activitySnapshot struct {
	xmax      string
	xip       int
	prepared  int
	otherSess int
}

func readActivitySnapshot(ctx context.Context, conn *pgx.Conn) (activitySnapshot, error) {
	var snap activitySnapshot
	err := conn.QueryRow(ctx, `
		SELECT pg_catalog.pg_snapshot_xmax(pg_catalog.pg_current_snapshot())::pg_catalog.text,
		       (SELECT pg_catalog.count(*) FROM pg_catalog.pg_snapshot_xip(pg_catalog.pg_current_snapshot())),
		       (SELECT pg_catalog.count(*) FROM pg_catalog.pg_prepared_xacts),
		       (SELECT pg_catalog.count(*) FROM pg_catalog.pg_stat_activity WHERE pid <> pg_catalog.pg_backend_pid() AND (backend_type = 'client backend' OR datname IS NOT NULL))`).Scan(
		&snap.xmax, &snap.xip, &snap.prepared, &snap.otherSess)
	return snap, err
}

func readStoppedControlNextXID(dir string) (string, bool) {
	bin, err := BinDir()
	if err != nil {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(bin, exe("pg_controldata")), "-D", dir)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "LANG=C", "LC_MESSAGES=C")
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	shutDown := false
	nextXID := ""
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if val, ok := strings.CutPrefix(line, "Database cluster state:"); ok {
			shutDown = strings.TrimSpace(val) == "shut down"
		} else if val, ok := strings.CutPrefix(line, "Latest checkpoint's NextXID:"); ok {
			raw := strings.TrimSpace(val)
			sep := ":"
			if !strings.Contains(raw, ":") && strings.Contains(raw, "/") {
				sep = "/"
			}
			epochStr, xidStr, ok := strings.Cut(raw, sep)
			if !ok {
				return "", false
			}
			epoch, err1 := strconv.ParseUint(strings.TrimSpace(epochStr), 10, 32)
			xid, err2 := strconv.ParseUint(strings.TrimSpace(xidStr), 10, 32)
			if err1 != nil || err2 != nil {
				return "", false
			}
			nextXID = strconv.FormatUint((epoch<<32)|xid, 10)
		}
	}
	if !shutDown || nextXID == "" {
		return "", false
	}
	return nextXID, true
}

func (s *server) captureLiveDump(ctx context.Context) ([]state.Table, string, bool) {
	s.closePredConn()
	if !s.startConf.valid || s.startSettingsHash == "" {
		return nil, "", false
	}
	if nowConf := readConfSnapshot(s.dir); !nowConf.valid || nowConf != s.startConf {
		return nil, "", false
	}
	conn, err := s.connectNoEventTriggers(ctx, s.database)
	if err != nil {
		return nil, "", false
	}
	defer conn.Close(ctx)
	var hasCustomCatalog bool
	if err := conn.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM pg_catalog.pg_cast
			WHERE oid >= '16384'
		) OR EXISTS (
			SELECT 1
			FROM pg_catalog.pg_proc p
			JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
			WHERE p.oid >= '16384'
			  AND n.nspname = 'pg_catalog'
		) OR EXISTS (
			SELECT 1
			FROM pg_catalog.pg_operator o
			JOIN pg_catalog.pg_namespace n ON n.oid = o.oprnamespace
			WHERE o.oid >= '16384'
			  AND n.nspname = 'pg_catalog'
		)`).Scan(&hasCustomCatalog); err != nil || hasCustomCatalog {
		return nil, "", false
	}
	if ok, err := quiesce(ctx, conn); err != nil || !ok {
		return nil, "", false
	}
	before, err := readActivitySnapshot(ctx, conn)
	if err != nil || before.xip != 0 || before.prepared != 0 || before.otherSess != 0 {
		return nil, "", false
	}
	if ok, err := s.configMatchesRestart(ctx, conn); err != nil || !ok {
		return nil, "", false
	}
	if s.hasEventTriggersGUC {
		var hasLoginTrigger bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_event_trigger WHERE evtevent = 'login' AND evtenabled <> 'D')`).Scan(&hasLoginTrigger); err != nil || hasLoginTrigger {
			return nil, "", false
		}
	}
	var hasCustomSerialization bool
	if err := conn.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM pg_catalog.pg_cast
			WHERE oid >= '16384'
		) OR EXISTS (
			SELECT 1
			FROM pg_catalog.pg_proc p
			JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
			WHERE p.oid >= '16384'
			  AND n.nspname = 'pg_catalog'
		) OR EXISTS (
			SELECT 1
			FROM pg_catalog.pg_operator o
			JOIN pg_catalog.pg_namespace n ON n.oid = o.oprnamespace
			WHERE o.oid >= '16384'
			  AND n.nspname = 'pg_catalog'
		) OR EXISTS (
			SELECT 1
			FROM pg_catalog.pg_class
			WHERE relkind = 'f'
		) OR EXISTS (
			SELECT 1
			FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE c.relkind = 'r'
			  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
			  AND n.nspname NOT LIKE 'pg_toast%'
			  AND c.relam IS DISTINCT FROM (SELECT oid FROM pg_catalog.pg_am WHERE amname = 'heap' AND amtype = 't')
		) OR EXISTS (
			SELECT 1
			FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			JOIN pg_catalog.pg_attribute a ON a.attrelid = c.oid
			JOIN pg_catalog.pg_type t ON t.oid = a.atttypid
			LEFT JOIN pg_catalog.pg_type elem ON elem.oid = t.typelem AND t.typelem <> '0'
			WHERE c.relkind IN ('r', 'p')
			  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
			  AND n.nspname NOT LIKE 'pg_toast%'
			  AND a.attnum > '0'
			  AND NOT a.attisdropped
			  AND (
				elem.typname LIKE 'reg%'
				OR (elem.oid IS NOT NULL AND elem.typtype NOT IN ('b', 'r', 'm'))
				OR NOT (
					(a.atttypid < '16384' AND t.typtype IN ('b', 'r', 'm') AND t.typname NOT LIKE 'reg%')
					OR (t.typtype = 'e' AND t.typelem = '0'
					    AND t.typoutput = 'pg_catalog.enum_out'::pg_catalog.regproc)
				)
			  )
		)`).Scan(&hasCustomSerialization); err != nil || hasCustomSerialization {
		return nil, "", false
	}
	tables, err := dumpConnReadOnly(ctx, conn)
	if err != nil {
		return nil, "", false
	}
	after, err := readActivitySnapshot(ctx, conn)
	if err != nil {
		return nil, "", false
	}
	confOK, err := s.configMatchesRestart(ctx, conn)
	if err != nil || !confOK || after.xmax != before.xmax || after.xip != 0 || after.prepared != 0 || after.otherSess != 0 {
		return nil, "", false
	}
	return tables, before.xmax, true
}

func dumpConnReadOnly(ctx context.Context, conn *pgx.Conn) ([]state.Table, error) {
	return dumpConnMode(ctx, conn, true)
}

func (s *server) DumpAndStop(ctx context.Context) ([]state.Table, bool, error) {
	return s.stopAfterCapture(s.captureLiveDump(ctx))
}

func (s *server) stopAfterCapture(tables []state.Table, beforeXmax string, ok bool) ([]state.Table, bool, error) {
	if beforeStopHook != nil {
		beforeStopHook(ok)
	}
	if err := s.Stop(); err != nil {
		return nil, false, err
	}
	if !ok {
		return nil, false, nil
	}
	if nowConf := readConfSnapshot(s.dir); !nowConf.valid || nowConf != s.startConf {
		return nil, false, nil
	}
	stoppedNextXID, ctrlOK := readStoppedControlNextXID(s.dir)
	if !ctrlOK || stoppedNextXID != beforeXmax {
		return nil, false, nil
	}
	return tables, true, nil
}

func (s *server) Dump(ctx context.Context) ([]state.Table, error) {
	s.closePredConn()
	conn, err := s.connect(ctx, s.database)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)
	return dumpConn(ctx, conn)
}

func (s *server) connectPredicate(ctx context.Context) (*pgx.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cfg, err := pgx.ParseConfig(s.url(s.database))
	if err != nil {
		return nil, err
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec
	cfg.RuntimeParams["default_transaction_read_only"] = "on"
	return pgx.ConnectConfig(ctx, cfg)
}

func (s *server) acquirePredConn(ctx context.Context) (uint64, uint64, *pgx.Conn, bool, context.Context, context.CancelFunc, error) {
	s.predMu.Lock()
	if s.predClosed {
		s.predMu.Unlock()
		return 0, 0, nil, false, nil, nil, context.Canceled
	}
	s.predNextID++
	id := s.predNextID
	epoch := s.predEpoch
	runCtx, runCancel := context.WithCancel(ctx)
	if s.predActive == nil {
		s.predActive = map[uint64]context.CancelFunc{}
	}
	s.predActive[id] = runCancel
	var conn *pgx.Conn
	for len(s.predIdle) > 0 {
		n := len(s.predIdle)
		cand := s.predIdle[n-1]
		s.predIdle[n-1] = nil
		s.predIdle = s.predIdle[:n-1]
		if cand != nil && !cand.IsClosed() {
			conn = cand
			break
		}
	}
	s.predMu.Unlock()
	if conn != nil {
		return id, epoch, conn, true, runCtx, runCancel, nil
	}
	conn, err := s.connectPredicate(runCtx)
	if err != nil {
		s.releasePredConn(id, epoch, nil, runCancel, false)
		return 0, 0, nil, false, nil, nil, err
	}
	return id, epoch, conn, false, runCtx, runCancel, nil
}

func (s *server) canPoolPredConnLocked(epoch uint64, reusable, closed bool) bool {
	return reusable && epoch == s.predEpoch && !closed && !s.predClosed && !s.exited() && len(s.predIdle) < 4
}

func (s *server) releasePredConn(id, epoch uint64, conn *pgx.Conn, runCancel context.CancelFunc, reusable bool) {
	if runCancel != nil {
		runCancel()
	}
	if conn != nil && reusable && !conn.IsClosed() {
		dctx, dcancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := conn.Exec(dctx, "DISCARD ALL")
		dcancel()
		if err != nil {
			reusable = false
		}
	}
	pooled := false
	if conn != nil {
		closed := conn.IsClosed()
		s.predMu.Lock()
		if s.canPoolPredConnLocked(epoch, reusable, closed) {
			s.predIdle = append(s.predIdle, conn)
			pooled = true
			if id != 0 {
				delete(s.predActive, id)
				if len(s.predActive) == 0 && s.predDrained != nil {
					close(s.predDrained)
					s.predDrained = nil
				}
			}
		}
		s.predMu.Unlock()
		if !pooled {
			cctx, ccancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = conn.Close(cctx)
			ccancel()
		}
	}
	if !pooled && id != 0 {
		s.predMu.Lock()
		delete(s.predActive, id)
		if len(s.predActive) == 0 && s.predDrained != nil {
			close(s.predDrained)
			s.predDrained = nil
		}
		s.predMu.Unlock()
	}
}

func (s *server) CheckPredicate(ctx context.Context, query, dbName string) (bool, error) {
	if err := state.ValidatePredicateSQLFor(query, state.DialectPostgres); err != nil {
		return false, err
	}
	if dbName != "" && dbName != s.database {
		return false, fmt.Errorf("%w: unknown database %q", state.ErrInvalidPredicate, dbName)
	}
	id, epoch, conn, fromIdle, runCtx, runCancel, err := s.acquirePredConn(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return false, err
		}
		return false, err
	}
	reusable := false
	defer func() {
		s.releasePredConn(id, epoch, conn, runCancel, reusable)
	}()

	tx, err := conn.BeginTx(runCtx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil && fromIdle && ctx.Err() == nil && runCtx.Err() == nil {
		s.releasePredConn(id, epoch, conn, runCancel, false)
		conn = nil
		id, epoch, conn, _, runCtx, runCancel, err = s.acquirePredConn(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				return false, err
			}
			return false, err
		}
		tx, err = conn.BeginTx(runCtx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	}
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, err
	}

	matched, qerr := evalPostgresPredicate(runCtx, tx, query)
	rbCtx, rbCancel := context.WithTimeout(context.Background(), 2*time.Second)
	rbErr := tx.Rollback(rbCtx)
	rbCancel()
	if rbErr == nil && ctx.Err() == nil && runCtx.Err() == nil {
		reusable = true
	}
	if qerr != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if errors.Is(qerr, context.DeadlineExceeded) || errors.Is(qerr, context.Canceled) {
			return false, qerr
		}
		return false, fmt.Errorf("%w: %v", state.ErrInvalidPredicate, qerr)
	}
	return matched, nil
}

func evalPostgresPredicate(ctx context.Context, tx pgx.Tx, query string) (bool, error) {
	rows, err := tx.Query(ctx, query)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	fds := rows.FieldDescriptions()
	for rows.Next() {
		if len(fds) != 1 {
			return true, nil
		}
		vals, err := rows.Values()
		if err != nil {
			return false, err
		}
		if state.ValueTruthy(predicateValue(vals[0])) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func predicateValue(v any) any {
	switch x := v.(type) {
	case pgtype.Numeric:
		if !x.Valid {
			return nil
		}
		if x.NaN || x.InfinityModifier != pgtype.Finite {
			return true
		}
		return x.Int != nil && x.Int.Sign() != 0
	case *pgtype.Numeric:
		if x == nil || !x.Valid {
			return nil
		}
		if x.NaN || x.InfinityModifier != pgtype.Finite {
			return true
		}
		return x.Int != nil && x.Int.Sign() != 0
	}
	return v
}

func dumpConn(ctx context.Context, conn *pgx.Conn) ([]state.Table, error) {
	return dumpConnMode(ctx, conn, false)
}

func dumpConnMode(ctx context.Context, conn *pgx.Conn, readOnly bool) ([]state.Table, error) {
	rows, err := conn.Query(ctx, `
		SELECT n.nspname, c.relname,
		  COALESCE(ARRAY(
		    SELECT a.attname::pg_catalog.text
		    FROM pg_catalog.pg_index i
		    JOIN pg_catalog.pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY(i.indkey)
		    WHERE i.indrelid = c.oid AND i.indisprimary
		    ORDER BY pg_catalog.array_position(i.indkey::pg_catalog.int2[], a.attnum)
		  ), ARRAY[]::pg_catalog.text[]),
		  cols.names, cols.types
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		CROSS JOIN LATERAL (
		    SELECT pg_catalog.array_agg(a.attname::pg_catalog.text ORDER BY a.attnum) AS names,
		           pg_catalog.array_agg(a.atttypid ORDER BY a.attnum) AS types
		    FROM pg_catalog.pg_attribute a
		    WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		) cols
		WHERE c.relkind IN ('r', 'p')
		  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
		  AND n.nspname NOT LIKE 'pg_toast%'
		ORDER BY n.nspname, c.relname`)
	if err != nil {
		return nil, err
	}
	type rel struct {
		schema, name string
		key, cols    []string
		types        []uint32
		projection   string
	}
	var rels []rel
	utf8 := conn.PgConn().ParameterStatus("client_encoding") == "UTF8" && conn.PgConn().ParameterStatus("server_encoding") == "UTF8"
	for rows.Next() {
		var r rel
		if err := rows.Scan(&r.schema, &r.name, &r.key, &r.cols, &r.types); err != nil {
			rows.Close()
			return nil, err
		}
		if r.key == nil {
			r.key = []string{}
		}
		if r.cols == nil {
			r.cols = []string{}
		}
		if utf8 {
			r.projection = directDumpProjection(r.cols, r.types)
		}
		rels = append(rels, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(rels) == 0 {
		return nil, nil
	}
	tables := make([]state.Table, 0, len(rels))
	decoder := newRowDecoder()
	type pendingRows struct {
		table   int
		collect func() ([]state.Row, error)
	}
	var pending []pendingRows
	for start := 0; start < len(rels); start += dumpBatchSize {
		chunk := rels[start:min(start+dumpBatchSize, len(rels))]
		var batch pgx.Batch
		if readOnly {
			batch.Queue("BEGIN TRANSACTION READ ONLY")
		}
		for _, r := range chunk {
			projection := "pg_catalog.row_to_json(t)::pg_catalog.text"
			if r.projection != "" {
				projection = r.projection
			}
			batch.Queue("SELECT " + projection + " FROM " + pgx.Identifier{r.schema, r.name}.Sanitize() + " t")
		}
		if readOnly {
			batch.Queue("ROLLBACK")
		}
		br := conn.SendBatch(ctx, &batch)
		if readOnly {
			if _, err := br.Exec(); err != nil {
				br.Close()
				_, _ = conn.Exec(ctx, "ROLLBACK")
				return nil, err
			}
		}
		for _, r := range chunk {
			name := r.name
			if r.schema != "public" {
				name = r.schema + "." + r.name
			}
			qrows, err := br.Query()
			if err != nil {
				br.Close()
				if readOnly {
					_, _ = conn.Exec(ctx, "ROLLBACK")
				}
				return nil, fmt.Errorf("table %s: %w", name, err)
			}
			var data []state.Row
			if r.projection != "" {
				var collect func() ([]state.Row, error)
				if collect, err = decoder.readDirect(qrows, r.cols, r.types); err == nil {
					pending = append(pending, pendingRows{table: len(tables), collect: collect})
				}
			} else {
				data, err = readDumpRows(qrows)
			}
			if err != nil {
				br.Close()
				if readOnly {
					_, _ = conn.Exec(ctx, "ROLLBACK")
				}
				return nil, fmt.Errorf("table %s: %w", name, err)
			}
			tables = append(tables, state.Table{Name: name, Key: r.key, Columns: r.cols, Rows: data})
		}
		if readOnly {
			if _, err := br.Exec(); err != nil {
				br.Close()
				_, _ = conn.Exec(ctx, "ROLLBACK")
				return nil, err
			}
		}
		if err := br.Close(); err != nil {
			if readOnly {
				_, _ = conn.Exec(ctx, "ROLLBACK")
			}
			return nil, err
		}
	}
	for _, p := range pending {
		data, err := p.collect()
		if err != nil {
			return nil, fmt.Errorf("table %s: %w", tables[p.table].Name, err)
		}
		tables[p.table].Rows = data
	}
	return tables, nil
}

func readDumpRows(rows pgx.Rows) ([]state.Row, error) {
	defer rows.Close()
	out := []state.Row{}
	var buf bytes.Buffer
	pending := 0
	flush := func() error {
		if pending == 0 {
			return nil
		}
		dec := json.NewDecoder(&buf)
		dec.UseNumber()
		for i := 0; i < pending; i++ {
			var row state.Row
			if err := dec.Decode(&row); err != nil {
				return err
			}
			out = append(out, row)
		}
		buf.Reset()
		pending = 0
		return nil
	}
	for rows.Next() {
		buf.Write(rows.RawValues()[0])
		buf.WriteByte('\n')
		pending++
		if buf.Len() >= dumpDecodeChunkBytes {
			if err := flush(); err != nil {
				return nil, err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return out, nil
}

func dumpWireType(oid uint32) uint32 {
	switch oid {
	case pgtype.TextOID, pgtype.VarcharOID, pgtype.BoolOID, pgtype.Int2OID, pgtype.Int4OID, pgtype.Int8OID:
		return oid
	case pgtype.TimestampOID, pgtype.TimestamptzOID, pgtype.DateOID, pgtype.NumericOID, pgtype.Float4OID, pgtype.Float8OID, pgtype.UUIDOID:
		return pgtype.JSONOID
	default:
		return 0
	}
}

func directDumpProjection(cols []string, types []uint32) string {
	if len(cols) == 0 || len(cols) != len(types) {
		return ""
	}
	projection := make([]string, len(cols))
	for i, oid := range types {
		id := pgx.Identifier{"t", cols[i]}.Sanitize()
		switch dumpWireType(oid) {
		case 0:
			return ""
		case pgtype.JSONOID:
			id = "pg_catalog.to_json(" + id + ")"
		}
		projection[i] = id
	}
	return strings.Join(projection, ",")
}

const (
	dumpChunkRows  = 1024
	dumpChunkBytes = 256 << 10
)

type dumpChunk struct {
	data    []byte
	cellEnd []int32
	rows    int
}

const nullCell = -1

func readDirectRows(rows pgx.Rows, cols []string, types []uint32) ([]state.Row, error) {
	collect, err := newRowDecoder().readDirect(rows, cols, types)
	if err != nil {
		return nil, err
	}
	return collect()
}

type rowDecoder struct {
	slots chan struct{}
}

func newRowDecoder() *rowDecoder {
	return &rowDecoder{slots: make(chan struct{}, dumpDecodeWorkers())}
}

func (p *rowDecoder) readDirect(rows pgx.Rows, cols []string, types []uint32) (func() ([]state.Row, error), error) {
	defer rows.Close()
	fields := rows.FieldDescriptions()
	if len(fields) != len(cols) {
		return nil, errors.New("column count changed during dump")
	}
	for i, field := range fields {
		if field.DataTypeOID != dumpWireType(types[i]) {
			return nil, fmt.Errorf("column %s changed type during dump", cols[i])
		}
	}
	d := directDecoder{cols: cols, fields: slices.Clone(fields)}
	type decoded struct {
		rows []state.Row
		err  error
	}
	var results []*decoded
	var wg sync.WaitGroup
	dispatch := func(c *dumpChunk) {
		res := &decoded{}
		results = append(results, res)
		p.slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-p.slots }()
			res.rows, res.err = d.decode(c)
		})
	}
	var c *dumpChunk
	total, lastBytes := 0, 4096
	for rows.Next() {
		if c == nil {
			c = &dumpChunk{data: make([]byte, 0, lastBytes+lastBytes/8), cellEnd: make([]int32, 0, dumpChunkRows*len(cols))}
		}
		for _, b := range rows.RawValues() {
			if b == nil {
				c.cellEnd = append(c.cellEnd, nullCell)
				continue
			}
			c.data = append(c.data, b...)
			c.cellEnd = append(c.cellEnd, int32(len(c.data)))
		}
		c.rows++
		total++
		if c.rows == dumpChunkRows || len(c.data) >= dumpChunkBytes {
			lastBytes = min(len(c.data), dumpChunkBytes)
			dispatch(c)
			c = nil
		}
	}
	if c != nil {
		dispatch(c)
	}
	if err := rows.Err(); err != nil {
		wg.Wait()
		return nil, err
	}
	return func() ([]state.Row, error) {
		wg.Wait()
		out := make([]state.Row, 0, total)
		for _, res := range results {
			if res.err != nil {
				return nil, res.err
			}
			if len(results) == 1 {
				return res.rows, nil
			}
			out = append(out, res.rows...)
		}
		return out, nil
	}, nil
}

func dumpDecodeWorkers() int {
	return max(1, min(4, runtime.GOMAXPROCS(0)/2))
}

type directDecoder struct {
	cols   []string
	fields []pgconn.FieldDescription
}

func (d directDecoder) decode(c *dumpChunk) ([]state.Row, error) {
	data := string(c.data)
	out := make([]state.Row, c.rows)
	prev := make([]any, len(d.cols))
	start := int32(0)
	k := 0
	for r := range out {
		row := make(state.Row, len(d.cols))
		for i, col := range d.cols {
			end := c.cellEnd[k]
			k++
			if end == nullCell {
				row[col] = nil
				continue
			}
			b := data[start:end]
			start = end
			switch d.fields[i].DataTypeOID {
			case pgtype.BoolOID:
				row[col] = b[0] == 1 || b[0] == 't'
				continue
			case pgtype.Int2OID, pgtype.Int4OID, pgtype.Int8OID:
				if d.fields[i].Format == pgx.TextFormatCode {
					row[col] = json.Number(b)
				} else {
					var n int64
					switch len(b) {
					case 2:
						n = int64(int16(binary.BigEndian.Uint16([]byte(b))))
					case 4:
						n = int64(int32(binary.BigEndian.Uint32([]byte(b))))
					case 8:
						n = int64(binary.BigEndian.Uint64([]byte(b)))
					default:
						return nil, fmt.Errorf("invalid integer for column %s", col)
					}
					row[col] = json.Number(strconv.FormatInt(n, 10))
				}
				continue
			case pgtype.JSONOID:
				if len(b) < 2 || b[0] != '"' {
					row[col] = json.Number(b)
					continue
				}
				b = b[1 : len(b)-1]
			}
			if s, ok := prev[i].(string); !ok || s != b {
				prev[i] = b
			}
			row[col] = prev[i]
		}
		out[r] = row
	}
	return out, nil
}
