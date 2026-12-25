package ui

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
	"github.com/LynnfiniteOrg/doppel/internal/localhttp"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/scenario"
	"github.com/LynnfiniteOrg/doppel/internal/storeview"
)

const (
	replayLimit      = 16 << 20
	expectLimit      = 4 << 20
	staleConfig      = "configuration changed on disk; refresh before saving"
	needScenarioName = "scenario name is required"
)

type statusError struct {
	code int
	msg  string
}

func (e *statusError) Error() string { return e.msg }

func httpErr(code int, msg string) error { return &statusError{code, msg} }

func httpErrf(code int, format string, args ...any) error {
	return &statusError{code, fmt.Sprintf(format, args...)}
}

func asHTTP(code int, err error) error {
	if se := (*statusError)(nil); err == nil || errors.As(err, &se) {
		return err
	}
	return &statusError{code, err.Error()}
}

func api(fn func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := fn(w, r); err != nil {
			code := http.StatusInternalServerError
			if se := (*statusError)(nil); errors.As(err, &se) {
				code = se.code
			}
			localhttp.Error(w, code, err.Error())
		}
	}
}

func sendJSON(w http.ResponseWriter, v any) error {
	localhttp.JSON(w, http.StatusOK, v)
	return nil
}

func decodeJSONWithNumbers(r io.Reader, v any) error {
	dec := json.NewDecoder(r)
	dec.UseNumber()
	return dec.Decode(v)
}

func decodeJSONBytes(b []byte, v any) error { return decodeJSONWithNumbers(bytes.NewReader(b), v) }

func decodeJSON[T any](w http.ResponseWriter, r *http.Request, limit int64) (T, error) {
	var v T
	return v, asHTTP(http.StatusBadRequest, decodeJSONWithNumbers(http.MaxBytesReader(w, r.Body, limit), &v))
}

func marshalCleanJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func indentJSON(raw []byte) ([]byte, error) {
	var formatted bytes.Buffer
	if err := json.Indent(&formatted, raw, "", "  "); err != nil {
		return nil, httpErr(http.StatusBadRequest, err.Error())
	}
	formatted.WriteByte('\n')
	return formatted.Bytes(), nil
}

func (a *app) readProjectFile(rel string, limit int64) ([]byte, error) {
	root, err := os.OpenRoot(a.configDir)
	if err != nil {
		return nil, httpErr(http.StatusInternalServerError, err.Error())
	}
	defer root.Close()
	f, err := storeview.SafeOpen(root, filepath.FromSlash(rel))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return nil, httpErr(http.StatusInternalServerError, err.Error())
	}
	return b, nil
}

type existingGuard struct {
	limit                 int64
	parse                 func([]byte) error
	notA, changed, absent string
}

func (a *app) checkExisting(rel, revision string, g existingGuard) error {
	b, err := a.readProjectFile(rel, g.limit)
	switch se := (*statusError)(nil); {
	case errors.As(err, &se):
	case errors.Is(err, os.ErrNotExist) && revision != "":
		return httpErr(http.StatusConflict, g.absent)
	case err == nil && g.parse(b) != nil:
		return httpErrf(http.StatusConflict, "target %q already exists and is not %s", rel, g.notA)
	case err == nil && revision != "" && contentRevision(b) != revision:
		return httpErr(http.StatusConflict, g.changed)
	}
	return nil
}

func (a *app) validateConfigBytes(raw []byte) (*config.Config, []InputFileView, []string, error) {
	cfg, err := config.Parse(raw, a.configDir, a.configFile)
	if err != nil {
		return nil, nil, nil, err
	}
	matched, warns := []InputFileView{}, []string{}
	if fp, w, err := inputs.Compute(cfg, a.store); err != nil {
		warns = append(warns, err.Error())
	} else if fp != nil {
		matched = classifyInputFiles(cfg, fp.Files)
		if w != nil {
			warns = w
		}
	}
	return cfg, matched, warns, nil
}

type configPayload struct {
	Raw      string `json:"raw"`
	Revision string `json:"revision,omitempty"`
}

func (a *app) handleConfigValidate(w http.ResponseWriter, r *http.Request) error {
	req, err := decodeJSON[configPayload](w, r, 2<<20)
	if err != nil {
		return err
	}
	cfg, matched, warns, err := a.validateConfigBytes([]byte(req.Raw))
	if err != nil {
		return sendJSON(w, map[string]any{"valid": false, "error": err.Error(), "files": []InputFileView{}, "warnings": []string{}})
	}
	return sendJSON(w, map[string]any{"valid": true, "config": cfg, "files": matched, "warnings": warns})
}

func (a *app) handleConfigSave(w http.ResponseWriter, r *http.Request) error {
	req, err := decodeJSON[configPayload](w, r, 2<<20)
	if err != nil {
		return err
	}
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	if cur, err := os.ReadFile(a.configPath); req.Revision != "" && err == nil && contentRevision(cur) != req.Revision {
		return httpErr(http.StatusConflict, staleConfig)
	}
	cfg, matched, warns, err := a.validateConfigBytes([]byte(req.Raw))
	if err != nil {
		return asHTTP(http.StatusBadRequest, err)
	}
	formatted, err := indentJSON([]byte(req.Raw))
	if err == nil {
		err = safeWriteAtomic(a.configDir, a.configFile, formatted, 0o600)
	}
	if err != nil {
		return err
	}
	a.jobs.notifyStateChanged()
	return sendJSON(w, map[string]any{"saved": true, "config": cfg, "raw": string(formatted), "revision": contentRevision(formatted), "files": matched, "warnings": warns})
}

type uiStep struct {
	RecordedBase string             `json:"recorded_base,omitempty"`
	Method       string             `json:"method"`
	Path         string             `json:"path"`
	Query        url.Values         `json:"query,omitempty"`
	Headers      http.Header        `json:"headers,omitempty"`
	BodyText     string             `json:"body_text,omitempty"`
	BodyBase64   string             `json:"body_base64,omitempty"`
	IsBinary     bool               `json:"is_binary,omitempty"`
	IsJSON       bool               `json:"is_json,omitempty"`
	Status       int                `json:"status"`
	ExpectJSON   bool               `json:"expect_json,omitempty"`
	Bindings     []scenario.Binding `json:"bindings,omitempty"`
	SampleResp   any                `json:"sample_response,omitempty"`
}

type uiScenarioPayload struct {
	Name           string            `json:"name"`
	Kind           string            `json:"kind"`
	Timeout        string            `json:"timeout,omitempty"`
	Command        []string          `json:"command,omitempty"`
	StartEarly     bool              `json:"start_early,omitempty"`
	ExitCode       int               `json:"exit_code,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	ReplayPath     string            `json:"replay_path,omitempty"`
	Steps          []uiStep          `json:"steps,omitempty"`
	Revision       string            `json:"revision,omitempty"`
	ReplayRevision string            `json:"replay_revision,omitempty"`
}

func stepsToUI(steps []scenario.Step) []uiStep {
	out := make([]uiStep, 0, len(steps))
	for _, s := range steps {
		u := uiStep{RecordedBase: s.RecordedBase, Method: s.Method, Path: s.Path, Query: s.Query, Headers: s.Headers, Status: s.Status, ExpectJSON: s.ExpectJSON, Bindings: s.Bindings}
		switch {
		case s.JSONBody != nil:
			u.IsJSON, u.BodyText = true, string(s.JSONBody)
		case len(s.Body) == 0:
		case utf8.Valid(s.Body) && !bytes.ContainsRune(s.Body, 0):
			u.BodyText = string(s.Body)
		default:
			u.IsBinary, u.BodyBase64 = true, base64.StdEncoding.EncodeToString(s.Body)
		}
		if u.Bindings == nil {
			u.Bindings = []scenario.Binding{}
		}
		out = append(out, u)
	}
	return out
}

func uiToSteps(steps []uiStep) ([]scenario.Step, error) {
	out := make([]scenario.Step, 0, len(steps))
	for i, u := range steps {
		var body []byte
		var jsonBody json.RawMessage
		switch {
		case u.IsJSON && u.IsBinary:
			return nil, fmt.Errorf("step %d cannot use both JSON and binary bodies", i)
		case u.IsJSON && u.BodyText != "":
			jsonBody = json.RawMessage(u.BodyText)
		case u.IsBinary && u.BodyBase64 != "":
			b, err := base64.StdEncoding.DecodeString(u.BodyBase64)
			if err != nil {
				return nil, fmt.Errorf("step %d invalid base64 body: %w", i, err)
			}
			body = b
		case !u.IsBinary && u.BodyText != "":
			body = []byte(u.BodyText)
		}
		out = append(out, scenario.Step{RecordedBase: u.RecordedBase, Method: strings.ToUpper(strings.TrimSpace(u.Method)), Path: strings.TrimSpace(u.Path),
			Query: u.Query, Headers: u.Headers, Body: body, JSONBody: jsonBody, Status: u.Status, ExpectJSON: u.ExpectJSON, Bindings: u.Bindings})
	}
	return out, nil
}

func isValidScenarioName(name string) bool {
	return name != "" && name != "all" && !strings.HasPrefix(name, "-") && !strings.ContainsAny(name, `/\`) && !strings.Contains(name, "..")
}

func (a *app) handleScenarioGet(w http.ResponseWriter, r *http.Request) error {
	name := r.URL.Query().Get("name")
	if name == "" {
		return httpErr(http.StatusBadRequest, needScenarioName)
	}
	rawCfg, err := os.ReadFile(a.configPath)
	if err != nil {
		return err
	}
	cfg, err := config.Parse(rawCfg, a.configDir, a.configFile)
	if err != nil {
		return err
	}
	sc, ok := cfg.Scenarios[name]
	if !ok {
		return httpErrf(http.StatusNotFound, "scenario %q not found", name)
	}
	var rawDoc struct {
		Scenarios map[string]struct {
			Timeout string `json:"timeout"`
		} `json:"scenarios"`
	}
	_ = json.Unmarshal(rawCfg, &rawDoc)
	resp := uiScenarioPayload{Name: name, Timeout: rawDoc.Scenarios[name].Timeout, Revision: contentRevision(rawCfg)}
	if sc.Replay == "" {
		resp.Kind, resp.Command, resp.Env = "command", sc.Command, sc.Env
		resp.StartEarly = sc.StartEarly
		resp.ExitCode = sc.ExitCode
		if resp.Env == nil {
			resp.Env = map[string]string{}
		}
		return sendJSON(w, resp)
	}
	resp.Kind, resp.ReplayPath = "replay", sc.Replay
	if !filepath.IsLocal(filepath.FromSlash(sc.Replay)) {
		return httpErr(http.StatusBadRequest, "replay file must stay inside project directory")
	}
	rb, err := a.readProjectFile(sc.Replay, replayLimit)
	if err != nil {
		return asHTTP(http.StatusBadRequest, err)
	}
	f, err := scenario.Parse(bytes.NewReader(rb))
	if err != nil {
		return asHTTP(http.StatusBadRequest, err)
	}
	resp.Steps, resp.ReplayRevision = stepsToUI(f.Steps), contentRevision(rb)
	return sendJSON(w, resp)
}

func (a *app) loadScenarioDoc(revision, staleMsg string) ([]byte, map[string]json.RawMessage, map[string]json.RawMessage, error) {
	raw, err := os.ReadFile(a.configPath)
	if err != nil {
		return nil, nil, nil, err
	}
	if revision != "" && contentRevision(raw) != revision {
		return nil, nil, nil, httpErr(http.StatusConflict, staleMsg)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil, nil, err
	}
	scenarios := map[string]json.RawMessage{}
	if existing, ok := doc["scenarios"]; ok {
		_ = json.Unmarshal(existing, &scenarios)
	}
	return raw, doc, scenarios, nil
}

func (a *app) renderConfigDoc(doc, scenarios map[string]json.RawMessage) ([]byte, error) {
	scBytes, err := marshalCleanJSON(scenarios)
	if err != nil {
		return nil, err
	}
	doc["scenarios"] = json.RawMessage(bytes.TrimSpace(scBytes))
	updated, err := marshalCleanJSON(doc)
	if err != nil {
		return nil, err
	}
	if _, _, _, err := a.validateConfigBytes(updated); err != nil {
		return nil, asHTTP(http.StatusBadRequest, err)
	}
	return updated, nil
}

func (a *app) buildReplay(req uiScenarioPayload, cfg *config.Config) (string, []byte, error) {
	steps, err := uiToSteps(req.Steps)
	sf := &scenario.File{Version: 1, Steps: steps}
	if err == nil {
		err = sf.Validate()
	}
	rawReplay := strings.TrimSpace(req.ReplayPath)
	if rawReplay == "" {
		rawReplay = "scenarios/" + req.Name + ".json"
	}
	rel := ""
	if err == nil {
		rel, err = a.validateProjectJSONTarget(rawReplay)
	}
	if err != nil {
		return "", nil, asHTTP(http.StatusBadRequest, err)
	}
	for otherName, other := range cfg.Scenarios {
		if otherName != req.Name && other.Replay != "" && strings.EqualFold(filepath.ToSlash(filepath.Clean(filepath.FromSlash(other.Replay))), rel) {
			return "", nil, httpErrf(http.StatusConflict, "replay file %q is already used by scenario %q", rel, otherName)
		}
	}
	err = a.checkExisting(rel, req.ReplayRevision, existingGuard{
		limit:   replayLimit,
		parse:   func(b []byte) error { _, err := scenario.Parse(bytes.NewReader(b)); return err },
		notA:    "a doppel replay scenario",
		changed: "replay file changed on disk; reload scenario before saving",
		absent:  "replay file was removed on disk; reload scenario before saving",
	})
	if err != nil {
		return "", nil, err
	}
	b, err := marshalCleanJSON(sf)
	return rel, b, err
}

func (a *app) handleScenarioSave(w http.ResponseWriter, r *http.Request) error {
	req, err := decodeJSON[uiScenarioPayload](w, r, 8<<20)
	if err != nil {
		return err
	}
	req.Name = strings.TrimSpace(req.Name)
	if !isValidScenarioName(req.Name) {
		return httpErr(http.StatusBadRequest, "scenario name must be non-empty, not \"all\", not start with \"-\", and contain no path separators")
	}
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	raw, doc, scenarios, err := a.loadScenarioDoc(req.Revision, staleConfig)
	if err != nil {
		return err
	}
	curCfg, err := config.Parse(raw, a.configDir, a.configFile)
	if err != nil {
		return err
	}
	entry := map[string]any{}
	if timeout := strings.TrimSpace(req.Timeout); timeout != "" {
		entry["timeout"] = timeout
	}
	var replayRel string
	var replayBytes []byte
	switch {
	case req.Kind == "replay":
		if replayRel, replayBytes, err = a.buildReplay(req, curCfg); err != nil {
			return err
		}
		entry["replay"] = replayRel
	case req.Kind != "command":
		return httpErr(http.StatusBadRequest, "kind must be \"replay\" or \"command\"")
	case len(req.Command) == 0:
		return httpErr(http.StatusBadRequest, "command scenario requires at least one argv element")
	default:
		entry["command"] = req.Command
		if req.StartEarly {
			entry["start_early"] = true
		}
		if req.ExitCode != 0 {
			entry["exit_code"] = req.ExitCode
		}
		if len(req.Env) > 0 {
			entry["env"] = req.Env
		}
	}
	entryBytes, err := marshalCleanJSON(entry)
	if err != nil {
		return err
	}
	scenarios[req.Name] = json.RawMessage(bytes.TrimSpace(entryBytes))
	updated, err := a.renderConfigDoc(doc, scenarios)
	if err != nil {
		return err
	}
	replayRev := ""
	if replayBytes != nil {
		replayRev = contentRevision(replayBytes)
		prior, perr := a.readProjectFile(replayRel, replayLimit)
		if err := safeWriteAtomic(a.configDir, replayRel, replayBytes, 0o600); err != nil {
			return err
		}
		defer func() {
			if err != nil {
				a.restoreReplay(replayRel, prior, perr == nil)
			}
		}()
	}
	if err = safeWriteAtomic(a.configDir, a.configFile, updated, 0o600); err != nil {
		return err
	}
	a.jobs.notifyStateChanged()
	return sendJSON(w, map[string]any{"saved": true, "name": req.Name, "replay_path": replayRel, "revision": contentRevision(updated), "replay_revision": replayRev})
}

func (a *app) restoreReplay(rel string, prior []byte, hadPrior bool) {
	if hadPrior {
		_ = safeWriteAtomic(a.configDir, rel, prior, 0o600)
	} else if root, err := os.OpenRoot(a.configDir); err == nil {
		_ = root.Remove(filepath.FromSlash(rel))
		_ = root.Close()
	}
}

func (a *app) handleScenarioDelete(w http.ResponseWriter, r *http.Request) error {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		return httpErr(http.StatusBadRequest, needScenarioName)
	}
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	_, doc, scenarios, err := a.loadScenarioDoc(r.URL.Query().Get("revision"), "configuration changed on disk; refresh before deleting")
	if err != nil {
		return err
	}
	if _, ok := scenarios[name]; !ok {
		return httpErrf(http.StatusNotFound, "scenario %q not found", name)
	}
	if len(scenarios) <= 1 {
		return httpErr(http.StatusBadRequest, "at least one scenario is required in doppel.json")
	}
	delete(scenarios, name)
	updated, err := a.renderConfigDoc(doc, scenarios)
	if err == nil {
		err = safeWriteAtomic(a.configDir, a.configFile, updated, 0o600)
	}
	if err != nil {
		return err
	}
	a.jobs.notifyStateChanged()
	return sendJSON(w, map[string]any{"deleted": name, "revision": contentRevision(updated)})
}

func (a *app) handleScenarioExport(w http.ResponseWriter, r *http.Request) error {
	req, err := decodeJSON[struct {
		Fork string `json:"fork"`
		Run  int    `json:"run"`
	}](w, r, jobBodyLimit)
	if err != nil {
		return err
	}
	if !isValidEntityName(req.Fork) || req.Run < 1 {
		return httpErr(http.StatusBadRequest, "valid fork name and run >= 1 are required")
	}
	root, err := os.OpenRoot(a.store)
	if err != nil {
		return httpErr(http.StatusNotFound, "store unavailable")
	}
	defer root.Close()
	f, err := storeview.SafeOpen(root, filepath.Join(runRelDir(req.Fork, req.Run), "calls.jsonl"))
	if err != nil {
		return httpErr(http.StatusNotFound, "calls.jsonl not found for that run")
	}
	calls, err := record.Read(io.LimitReader(f, callsLimit))
	_ = f.Close()
	if err != nil {
		return asHTTP(http.StatusBadRequest, err)
	}
	exported, result, err := scenario.Export(calls)
	if err != nil {
		return asHTTP(http.StatusBadRequest, err)
	}
	steps, i := stepsToUI(exported.Steps), 0
	for _, c := range calls {
		if c.Service == "app" && c.Kind == record.Response && i < len(steps) {
			steps[i].SampleResp = c.Response
			i++
		}
	}
	return sendJSON(w, map[string]any{"steps": steps, "result": result})
}

func (a *app) handleExpectGet(w http.ResponseWriter, r *http.Request) error {
	rel, err := a.validateProjectJSONTarget(r.URL.Query().Get("path"))
	if err != nil {
		return asHTTP(http.StatusBadRequest, err)
	}
	b, err := a.readProjectFile(rel, expectLimit)
	if errors.Is(err, os.ErrNotExist) {
		return asHTTP(http.StatusNotFound, err)
	} else if err != nil {
		return asHTTP(http.StatusBadRequest, err)
	}
	if _, err := diff.ParseExpectations(b); err != nil {
		return httpErr(http.StatusBadRequest, "file is not a valid doppel expectations file: "+err.Error())
	}
	return sendJSON(w, map[string]any{"path": rel, "raw": string(b), "revision": contentRevision(b)})
}

func (a *app) handleExpectSave(w http.ResponseWriter, r *http.Request) error {
	req, err := decodeJSON[struct {
		Path     string `json:"path"`
		Raw      string `json:"raw"`
		Revision string `json:"revision,omitempty"`
	}](w, r, expectLimit)
	if err != nil {
		return err
	}
	rawPath := strings.TrimSpace(req.Path)
	if rawPath == "" {
		rawPath = "expected.json"
	}
	rel, err := a.validateProjectJSONTarget(rawPath)
	if err == nil {
		_, err = diff.ParseExpectations([]byte(req.Raw))
	}
	if err != nil {
		return asHTTP(http.StatusBadRequest, err)
	}
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	err = a.checkExisting(rel, req.Revision, existingGuard{
		limit:   expectLimit,
		parse:   func(b []byte) error { _, err := diff.ParseExpectations(b); return err },
		notA:    "an expectations file",
		changed: "expectations file changed on disk; reload before saving",
		absent:  "expectations file was removed on disk; reload before saving",
	})
	if err != nil {
		return err
	}
	formatted, err := indentJSON([]byte(req.Raw))
	if err == nil {
		err = safeWriteAtomic(a.configDir, rel, formatted, 0o600)
	}
	if err != nil {
		return err
	}
	a.jobs.notifyStateChanged()
	return sendJSON(w, map[string]any{"saved": true, "path": rel, "revision": contentRevision(formatted)})
}

type comparisonReq struct {
	JobID        string              `json:"job_id,omitempty"`
	ComparisonID string              `json:"comparison_id,omitempty"`
	Report       *diff.Report        `json:"report,omitempty"`
	Check        *engine.CheckResult `json:"check,omitempty"`
}

func (a *app) loadStoredComparisonReport(id string) *diff.Report {
	if !isValidComparisonID(id) {
		return nil
	}
	root, err := os.OpenRoot(a.store)
	if err != nil {
		return nil
	}
	defer root.Close()
	var h struct {
		Report *diff.Report `json:"report"`
	}
	if !readJSON(root, filepath.Join("history", "comparisons", id), &h) {
		return nil
	}
	return h.Report
}

func scenarioReportsFromCheck(chk *engine.CheckResult) []diff.ScenarioReport {
	switch {
	case chk == nil:
		return nil
	case len(chk.Scenarios) > 0:
		out := make([]diff.ScenarioReport, 0, len(chk.Scenarios))
		for _, s := range chk.Scenarios {
			if s.Diff != nil {
				outcome, still := engine.OutcomeDifferences(s.Base, s.Branch, s.StillClock)
				out = append(out, diff.ScenarioReport{Name: s.Name, Report: s.Diff, Outcome: outcome, StillOutcome: still})
			}
		}
		return out
	case chk.Diff != nil:
		outcome, still := engine.OutcomeDifferences(chk.Base, chk.Branch, chk.StillClock)
		return []diff.ScenarioReport{{Report: chk.Diff, Outcome: outcome, StillOutcome: still}}
	}
	return nil
}

func (a *app) resolveComparisonTarget(req comparisonReq) (*engine.CheckResult, *diff.Report) {
	var chk engine.CheckResult
	var rep diff.Report
	switch kind, raw, _ := a.jobs.rawResult(req.JobID); {
	case kind == "check" && decodeJSONBytes(raw, &chk) == nil && (chk.Diff != nil || len(chk.Scenarios) > 0):
		return &chk, nil
	case kind == "diff" && decodeJSONBytes(raw, &rep) == nil:
		return nil, &rep
	}
	if stored := a.loadStoredComparisonReport(req.ComparisonID); stored != nil {
		return nil, stored
	}
	return req.Check, req.Report
}

func (a *app) handleExpectEvaluate(w http.ResponseWriter, r *http.Request) error {
	req, err := decodeJSON[struct {
		comparisonReq
		Raw string `json:"raw"`
	}](w, r, 8<<20)
	if err != nil {
		return err
	}
	exp, err := diff.ParseExpectations([]byte(req.Raw))
	if err != nil {
		return sendJSON(w, map[string]any{"valid": false, "error": err.Error()})
	}
	chk, rep := a.resolveComparisonTarget(req.comparisonReq)
	if sreps := scenarioReportsFromCheck(chk); len(sreps) > 0 {
		overall, each := exp.MatchCompared(sreps, max(1, len(chk.Scenarios)))
		byScenario := map[string]*diff.ExpectationResult{}
		for i, sr := range sreps {
			if sr.Name != "" && i < len(each) {
				byScenario[sr.Name] = each[i]
			}
		}
		return sendJSON(w, map[string]any{"valid": true, "evaluation": overall, "by_scenario": byScenario})
	}
	if rep == nil {
		return sendJSON(w, map[string]any{"valid": true})
	}
	res, _ := exp.MatchScenarios([]diff.ScenarioReport{{Report: rep}})
	return sendJSON(w, map[string]any{"valid": true, "evaluation": res})
}

func pick[T any](src []T, dst *[]T, i int) bool {
	if i < 0 || i >= len(src) {
		return false
	}
	*dst = []T{src[i]}
	return true
}

var sectionPickers = map[string]func(rep, sub *diff.Report, i int) bool{
	"database":  func(rep, sub *diff.Report, i int) bool { return pick(rep.Database, &sub.Database, i) },
	"setup":     func(rep, sub *diff.Report, i int) bool { return pick(rep.Setup, &sub.Setup, i) },
	"files":     func(rep, sub *diff.Report, i int) bool { return pick(rep.Files, &sub.Files, i) },
	"calls":     func(rep, sub *diff.Report, i int) bool { return pick(rep.Calls, &sub.Calls, i) },
	"emails":    func(rep, sub *diff.Report, i int) bool { return pick(rep.Emails, &sub.Emails, i) },
	"sms":       func(rep, sub *diff.Report, i int) bool { return pick(rep.SMS, &sub.SMS, i) },
	"responses": func(rep, sub *diff.Report, i int) bool { return pick(rep.Responses, &sub.Responses, i) },
	"blocked":   func(rep, sub *diff.Report, i int) bool { return pick(rep.Blocked, &sub.Blocked, i) },
}

type rulesReq struct {
	comparisonReq
	Scenario    string   `json:"scenario,omitempty"`
	Section     string   `json:"section,omitempty"`
	Index       *int     `json:"index,omitempty"`
	ExistingIDs []string `json:"existing_ids,omitempty"`
	ExistingRaw string   `json:"existing_raw,omitempty"`
	RemoveIDs   []string `json:"remove_ids,omitempty"`
}

var errExpectFormat = httpErr(http.StatusBadRequest, "expectations editor requires {\"expect\": [...]} format")

func ruleID(item any) string {
	m, _ := item.(map[string]any)
	id, _ := m["id"].(string)
	return id
}

func loadExistingRules(req rulesReq) (map[string]any, []any, map[string]bool, error) {
	used := map[string]bool{}
	for _, id := range req.ExistingIDs {
		used[id] = true
	}
	if strings.TrimSpace(req.ExistingRaw) == "" {
		return map[string]any{"expect": []any{}}, []any{}, used, nil
	}
	var baseDoc map[string]any
	if err := decodeJSONBytes([]byte(req.ExistingRaw), &baseDoc); err != nil || baseDoc == nil {
		return nil, nil, nil, httpErr(http.StatusBadRequest, "existing expectations JSON is invalid")
	}
	rules, ok := baseDoc["expect"].([]any)
	if !ok {
		return nil, nil, nil, errExpectFormat
	}
	for _, item := range rules {
		if id := ruleID(item); id != "" {
			used[id] = true
		}
	}
	return baseDoc, rules, used, nil
}

func (a *app) handleExpectRules(w http.ResponseWriter, r *http.Request) error {
	req, err := decodeJSON[rulesReq](w, r, 8<<20)
	if err != nil {
		return err
	}
	baseDoc, existing, used, err := loadExistingRules(req)
	if err != nil {
		return err
	}
	respond := func(merged []any, key string, value any) error {
		baseDoc["expect"] = merged
		rawBytes, err := marshalCleanJSON(baseDoc)
		if err != nil {
			return err
		}
		return sendJSON(w, map[string]any{key: value, "raw": strings.TrimSuffix(string(rawBytes), "\n")})
	}
	if len(req.RemoveIDs) > 0 {
		kept := slices.DeleteFunc(slices.Clone(existing), func(item any) bool { return ruleID(item) != "" && slices.Contains(req.RemoveIDs, ruleID(item)) })
		return respond(kept, "removed", len(existing)-len(kept))
	}
	toRules := func(findings []diff.Finding, scName string) []diff.Expectation {
		out := make([]diff.Expectation, 0, len(findings))
		for _, f := range findings {
			id := ""
			for n := 1; id == "" || used[id]; n++ {
				id = fmt.Sprintf("%s-%d", f.Section, n)
			}
			used[id] = true
			match := map[string]any{"a": nil, "b": nil}
			maps.Copy(match, f.Difference)
			out = append(out, diff.Expectation{ID: id, Section: f.Section, Match: match, Scenario: scName})
		}
		return out
	}
	respondRules := func(rules []diff.Expectation) error {
		merged := slices.Clone(existing)
		for _, rule := range rules {
			merged = append(merged, rule)
		}
		return respond(merged, "rules", rules)
	}
	chk, rep := a.resolveComparisonTarget(req.comparisonReq)
	if chk != nil && req.Index == nil {
		sreps, rules := scenarioReportsFromCheck(chk), []diff.Expectation{}
		for _, sr := range sreps {
			if req.Scenario != "" && sr.Name != req.Scenario {
				continue
			}
			tag, findings := "", sr.Report.Findings()
			if len(sreps) > 1 {
				tag = sr.Name
			}
			for _, o := range []*diff.Finding{sr.Outcome, sr.StillOutcome} {
				if o != nil {
					findings = append(findings, *o)
				}
			}
			rules = append(rules, toRules(findings, tag)...)
		}
		return respondRules(rules)
	}
	if rep == nil && chk != nil {
		for _, sc := range chk.Scenarios {
			if req.Scenario != "" && sc.Name == req.Scenario {
				rep = sc.Diff
				break
			}
		}
		if rep == nil && req.Scenario != "" && len(chk.Scenarios) > 0 {
			return httpErrf(http.StatusBadRequest, "scenario %q not found in check result", req.Scenario)
		}
		if rep == nil {
			if rep = chk.Diff; rep == nil && len(chk.Scenarios) > 0 {
				rep = chk.Scenarios[0].Diff
			}
		}
	}
	if rep == nil {
		return httpErr(http.StatusBadRequest, "report or check is required")
	}
	if req.Section == "" || req.Index == nil {
		return respondRules(toRules(rep.Findings(), req.Scenario))
	}
	picker, ok := sectionPickers[req.Section]
	if !ok {
		return httpErr(http.StatusBadRequest, "unknown section")
	}
	sub := &diff.Report{A: rep.A, B: rep.B}
	if !picker(rep, sub, *req.Index) {
		return httpErr(http.StatusBadRequest, req.Section+" index out of range")
	}
	return respondRules(toRules(sub.Findings(), req.Scenario))
}
