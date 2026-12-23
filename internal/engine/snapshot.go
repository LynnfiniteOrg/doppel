package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/clock"
	"github.com/LynnfiniteOrg/doppel/internal/envvars"
	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/inbox"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
	"github.com/LynnfiniteOrg/doppel/internal/outbound"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/state"
	"github.com/LynnfiniteOrg/doppel/internal/state/adapters"
)

type SnapshotOptions struct {
	Replace bool

	UnlessSame bool

	RecordHTTP bool
}

func (p *Project) Snapshot(ctx context.Context, name string, o SnapshotOptions) (*SnapshotMeta, error) {
	if err := checkName("snapshot", name); err != nil {
		return nil, err
	}
	final := p.snapshotDir(name)
	if !o.Replace {
		m, err := p.loadSnapshot(ctx, name)
		if errors.Is(err, errInvalidSnapshotMetadata) {
			return nil, errorf(ErrSnapshotExists, "snapshot %q exists (%v); pass --replace to rebuild it", name, err)
		}
		if err != nil && !hasCode(err, ErrSnapshotNotFound) {
			return nil, err
		}
		if _, statErr := os.Stat(final); m != nil || statErr == nil {
			msg := fmt.Sprintf("snapshot %q exists; pass --replace to rebuild it", name)
			if m != nil {
				if stale, changes := p.staleness(m.Inputs); stale == inputs.Stale {
					msg = fmt.Sprintf("snapshot %q exists and is stale (%s); pass --replace to rebuild it", name, inputs.Summary(changes))
				}
			}
			return nil, errorf(ErrSnapshotExists, "%s", msg)
		}
	}
	c := p.Config
	fingerprint, fingerprintWarnings, err := p.fingerprint()
	if err != nil {
		return nil, err
	}
	parent := filepath.Join(p.Store, "snapshots")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil, err
	}

	tmp, err := os.MkdirTemp(parent, "."+name+".building-*")
	if err != nil {
		return nil, err
	}
	logs := filepath.Join(tmp, "logs")
	if err := os.MkdirAll(logs, 0o755); err != nil {
		return nil, err
	}
	built := false
	defer func() {
		if !built {
			os.RemoveAll(tmp)
		}
	}()
	clk, err := newClock(c, c.ClockTime(), false, logs)
	if err != nil {
		return nil, err
	}
	defer clk.Close()
	st, err := adapters.New(c.State, p.stateEnv(c, clk))
	if err != nil {
		return nil, err
	}
	start := time.Now()
	stateLog, err := os.Create(filepath.Join(logs, "state.log"))
	if err != nil {
		return nil, err
	}
	defer stateLog.Close()
	stateDir := filepath.Join(tmp, "state")
	if err := st.Init(ctx, stateDir, stateLog); err != nil {
		return nil, fmt.Errorf("init state: %w", err)
	}
	filesDir := filepath.Join(tmp, files.Dir)
	if err := files.Prepare(filesDir, c.Files.Dirs); err != nil {
		return nil, err
	}
	running, err := st.Start(ctx, stateDir, stateLog)
	if err != nil {
		return nil, fmt.Errorf("start state: %w", err)
	}
	stopped := false
	defer func() {
		if !stopped {
			_ = running.Stop()
		}
	}()
	var recorded []string
	blocked, err := p.buildSnapshot(ctx, running, tmp, name, o.RecordHTTP, clk, &recorded)
	if err == nil {
		err = settleSnapshot(tmp, c.State, "seed")
	}
	var tables []state.Table
	var rows map[string]int
	cacheable := false
	if err == nil {
		if ld, ok := running.(state.LiveDumper); ok {
			stopped = true
			dumpCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			var liveOK bool
			tables, liveOK, err = ld.DumpAndStop(dumpCtx)
			cancel()
			if err != nil {
				err = fmt.Errorf("stop state: %w", err)
			} else if liveOK {
				cacheable = true
			} else {
				dumpAdapter, aerr := adapters.New(c.State, nil)
				if aerr != nil {
					err = fmt.Errorf("read snapshot: %w", aerr)
				} else if tables, err = dumpState(ctx, dumpAdapter, stateDir); err != nil {
					err = fmt.Errorf("read snapshot: %w", err)
				}
			}
		} else {
			if counter, ok := running.(state.SnapshotCounter); ok {
				rows = counter.SnapshotRows(ctx, maxStateDumpBytes)
			}
			if rows == nil {
				tables, err = running.Dump(ctx)
				if err != nil {
					err = fmt.Errorf("read snapshot: %w", err)
				}
				cacheable = true
			}
			stopped = true
			if serr := running.Stop(); err == nil && serr != nil {
				err = fmt.Errorf("stop state: %w", serr)
			}
		}
	} else {
		stopped = true
		_ = running.Stop()
	}
	if rows == nil {
		rows = make(map[string]int, len(tables))
		for _, t := range tables {
			rows[t.Name] = len(t.Rows)
		}
	}
	if cerr := clk.Close(); err == nil {
		err = cerr
	}

	if cerr := stateLog.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	if cacheable {
		_ = writeStateDump(tmp, c.State, tables)
	}
	tree, err := files.WriteManifest(filesDir, filepath.Join(tmp, files.ManifestName))
	if err != nil {
		return nil, err
	}
	warnings := append(append(p.shimWarnings(), fingerprintWarnings...), recorded...)
	if after, _, err := p.fingerprint(); err == nil {
		if changes := inputs.Compare(fingerprint, after); len(changes) > 0 {
			warnings = append(warnings, fmt.Sprintf("inputs changed while the snapshot was built (%s), so it is stale already; avoid generated outputs in snapshot.inputs; automatically selected command files and lockfiles cannot be excluded", inputs.Summary(changes)))
		}
	}
	meta := &SnapshotMeta{
		HTTPRecorded: o.RecordHTTP, Name: name, Project: c.Name, State: c.State, Clock: c.Clock, Seed: c.Seed,
		CreatedAt: time.Now().UTC(), DurationMS: time.Since(start).Milliseconds(), Rows: rows, Files: len(tree.Files),
		BlockedHosts: blocked,
		Warnings:     warnings,
		Inputs:       fingerprint,
	}
	if clk.Steps() {
		meta.ClockEnd = clk.Now().Format(clock.Layout)
	}
	if err := writeJSON(filepath.Join(tmp, "snapshot.json"), meta); err != nil {
		return nil, err
	}
	meta.DiskBytes = dirBytes(tmp)
	if err := writeJSON(filepath.Join(tmp, "snapshot.json"), meta); err != nil {
		return nil, err
	}
	mode := keepExisting
	if o.Replace {
		mode = replaceExisting
		if o.UnlessSame {
			mode = replaceUnlessSame
		}
	}
	retired, err := p.publish(ctx, name, tmp, meta, mode)
	if err != nil {
		return nil, err
	}
	built = true
	if retired {
		p.collectRetired()
	}
	meta.Path = final
	meta.Stale, meta.StaleInputs = p.staleness(meta.Inputs)
	if target, werr := p.ResolvePoolSize(nil); werr != nil {
		meta.Warnings = append(meta.Warnings, "warm fork pool: "+werr.Error())
	} else if target > 0 {
		if _, werr := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: name, Size: &target}); werr != nil {
			meta.Warnings = append(meta.Warnings, "warm fork pool: "+werr.Error())
		}
	}
	return meta, nil
}

func (p *Project) buildSnapshot(ctx context.Context, running state.Running, dir, name string, recordHTTP bool, clk *clock.Clock, warnings *[]string) ([]string, error) {
	c := p.Config
	logs := filepath.Join(dir, "logs")
	rec, err := record.Create(filepath.Join(logs, "calls.jsonl"))
	if err != nil {
		return nil, err
	}
	defer func() {
		*warnings = append(*warnings, rec.Warnings()...)
		rec.Close()
	}()
	out, err := outbound.Start(rec)
	if err != nil {
		return nil, err
	}
	defer out.Close()
	act := record.NewActivity()
	gate := record.NewGate()
	in := fakes.NewInbox(rec)
	fk, err := fakes.Start(c.Fakes, filepath.Join(dir, "fakes"), clk.Now, rec, act, gate, recordHTTP)
	if err != nil {
		return nil, err
	}
	if err := p.serveFakesTLS(c, out, fk, rec, logs); err != nil {
		fk.Close()
		return nil, err
	}
	routeFakes(out, fk)
	if err := prepareAppHost(c, out); err != nil {
		fk.Close()
		return nil, err
	}
	vars := map[string]string{envvars.Snapshot: name, envvars.FilesDir: filepath.Join(dir, files.Dir)}
	removeTemp, err := privateTemp(vars, rec)
	if err != nil {
		fk.Close()
		return nil, err
	}
	defer removeTemp()
	maps.Copy(vars, out.Env())
	maps.Copy(vars, appHostVars(c))
	maps.Copy(vars, running.Env())
	maps.Copy(vars, fk.Env())
	err = p.setupAndSeed(ctx, fk, in, running, out, act, vars, logs, clk, warnings)
	if cerr := closeFakes(fk); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	return out.Hosts(), nil
}

func (p *Project) setupAndSeed(ctx context.Context, fk *fakes.Set, in *inbox.Inbox, running state.Running, out *outbound.Proxy, act *record.Activity, vars map[string]string, logs string, clk *clock.Clock, warnings *[]string) error {
	c := p.Config
	for i, cmd := range c.Snapshot.Setup {
		argv, env, err := p.command(c, cmd, fmt.Sprintf("setup/%d", i), withSetupClock(vars, clk))
		if err != nil {
			return err
		}
		if err := runCommand(ctx, argv, c.Dir, env, filepath.Join(logs, fmt.Sprintf("setup-%d.log", i)), 30*time.Minute); err != nil {
			return errorf(ErrSetupFailed, "setup: %v", err)
		}
	}
	if err := settleSnapshot(filepath.Dir(logs), c.State, "setup"); err != nil {
		return err
	}
	port, url, release, err := appURL()
	if err != nil {
		return err
	}
	defer release()
	socket, cleanup, err := appSocket()
	if err != nil {
		return err
	}
	defer cleanup()
	transport := appTransport(url, socket)
	appVars, toApp := connectAppHost(c, out, vars, transport)
	mon, appVars, err := controlSocket(appVars, c.App.Idle.Waits())
	if err != nil {
		return err
	}
	defer mon.Close()
	requests := record.NewRequests()
	if clk.Steps() {
		requests.KeepPollsApart()
		fk.BeforeInbound(func() { clk.At(int64(requests.Next())) })
	}
	fk.SetApp(url, requests.Deliveries(toApp))
	a, err := p.startApp(ctx, c, "snapshot/app", withClock(appVars, clk), filepath.Join(logs, "app.log"), port, url, socket, requests)
	if err != nil {
		return err
	}
	defer a.stop()
	defer transport.CloseIdleConnections()
	seedVars := maps.Clone(vars)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	token := make([]byte, 16)
	if _, err := rand.Read(token); err != nil {
		l.Close()
		return err
	}
	prefix := "/_doppel/" + hex.EncodeToString(token)

	rec, err := record.Create(filepath.Join(logs, "seed-calls.jsonl"))
	if err != nil {
		l.Close()
		return err
	}
	defer func() {
		*warnings = append(*warnings, rec.Warnings()...)
		rec.Close()
	}()
	normalizePath(rec, vars["TMPDIR"], TempName)
	px := recordingProxy(c, prefix, a.url, clk.Transport(transport), rec, act, record.NewGate(), requests, mon)
	px.SetInbox(in)
	if pc, ok := running.(state.PredicateChecker); ok {
		px.SetPredicate(pc)
	}
	srv := &http.Server{Handler: px}
	go srv.Serve(l)
	defer srv.Close()
	seedVars[envvars.AppURL] = "http://" + l.Addr().String() + prefix
	for i, cmd := range c.Snapshot.Seed {
		argv, env, err := p.command(c, cmd, fmt.Sprintf("seed/%d", i), withClock(seedVars, clk))
		if err != nil {
			return err
		}
		if err := runCommand(ctx, argv, c.Dir, env, filepath.Join(logs, fmt.Sprintf("seed-%d.log", i)), 30*time.Minute); err != nil {
			return errorf(ErrSeedFailed, "seed: %v", err)
		}
	}
	px.Settle("at the end of the seed")
	flushNodeCompileCache(mon)
	return nil
}

func dumpState(ctx context.Context, s state.State, dir string) ([]state.Table, error) {
	if err := checkStateLinks(dir); err != nil {
		return nil, err
	}
	tables, err := state.DumpCopy(ctx, s, dir, io.Discard)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errorf(ErrStateMissing, "no state at %s", dir)
	}
	return tables, err
}
