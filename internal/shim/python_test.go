package shim

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/certs"
	"github.com/LynnfiniteOrg/doppel/internal/clock"
	"github.com/LynnfiniteOrg/doppel/internal/outbound"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func findPython(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"python3", "python"} {
		p, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		if exec.Command(p, "-c", "import sys").Run() == nil {
			return p
		}
	}
	if os.Getenv("CI") != "" {
		t.Fatal("python3/python is required on CI")
	}
	t.Skip("python is not installed")
	return ""
}

func pythonEnv(t *testing.T, extra ...string) []string {
	t.Helper()
	pyPath, err := PythonPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var env []string
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok {
			if strings.EqualFold(k, "PYTHONPATH") || strings.EqualFold(k, "PYTHONHASHSEED") {
				continue
			}
		}
		env = append(env, kv)
	}
	if cur := os.Getenv("PYTHONPATH"); cur != "" {
		pyPath += string(os.PathListSeparator) + cur
	}
	env = append(env, "PYTHONPATH="+pyPath)
	for _, kv := range extra {
		if v, ok := strings.CutPrefix(kv, "DOPPEL_SEED="); ok {
			env = append(env, "PYTHONHASHSEED="+PythonHashSeed(v))
		}
		env = append(env, kv)
	}
	return env
}

func runPythonJSON(t *testing.T, python string, env []string, dir, script string, args ...string) map[string]any {
	t.Helper()
	cmdArgs := append([]string{"-c", script}, args...)
	cmd := exec.Command(python, cmdArgs...)
	cmd.Dir = dir
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s: %v\n%s\n%s", python, err, stdout.String(), stderr.String())
	}
	var got map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("bad JSON: %v\n%s\n%s", err, stdout.String(), stderr.String())
	}
	return got
}

func TestPythonShimKeepsPythonsDateClasses(t *testing.T) {
	t.Parallel()
	python := findPython(t)
	const classes = `
import datetime
D, T, U = datetime.date, datetime.datetime, datetime.timezone.utc

class Meta(type): pass
class MetaDate(D, metaclass=Meta): pass
class MetaTime(T, metaclass=Meta): pass
class Date(D): pass
class Time(T): pass

def check():
    assert type(D) is type and type(T) is type
    for cls in (D, T, MetaDate, MetaTime, Date, Time):
        assert type(cls.today()) is cls and str(cls.today())[:10] == "2026-01-05", cls
    for cls in (T, MetaTime, Time):
        assert type(cls.now()) is cls and type(cls.utcnow()) is cls and cls.today() == cls.now(), cls
        assert cls.now(U).isoformat() == "2026-01-05T23:59:59.999999+00:00"
        assert cls.now(tz=U) == cls.utcnow().replace(tzinfo=U)
    assert not isinstance(T.now(), Time) and not isinstance(D.today(), T) and issubclass(Time, D)

check()
`
	const subinterpreters = `
try:
    from concurrent.interpreters import create
    run = lambda i, code: i.exec(code)
    close = lambda i: i.close()
except ImportError:
    try:
        from _interpreters import create, destroy as close, run_string as run
    except ImportError:
        try:
            from _xxsubinterpreters import create, destroy as close, run_string as run
        except ImportError:
            raise SystemExit
for _ in range(3):
    interpreter = create()
    assert run(interpreter, "import datetime; assert str(datetime.datetime.now())[:10] == str(datetime.date.today()) == '2026-01-05'") is None
    close(interpreter)
check()
`
	const calledBefore = `
import datetime
class Early(datetime.datetime): pass
names = [bytearray(b"now").decode() for _ in range(16)]
def read(): return {str(getattr(c, n)())[:10] for c in (Early, datetime.datetime) for n in names} | {str(Early.now())[:10]}
for _ in range(100): read()
import sitecustomize
assert read() == {"2026-01-05"}, read()
`
	const subinterpreterFirst = `
import sys
# On Windows, Python 3.12 can't close one that failed to load ctypes.
if sys.implementation.name == "cpython" and sys.version_info < ((3, 12) if sys.platform == "win32" else (3, 13)):
    import _xxsubinterpreters as interpreters
    first = interpreters.create()
    interpreters.run_string(first, "import site; site.execsitecustomize()")
    interpreters.destroy(first)
import sitecustomize
`
	const pureClasses = "import sys\nsys.modules['_datetime'] = None\nimport sitecustomize\n"
	const start = "\nsite.execsitecustomize()\nprint('used the real clock')\n"
	const noEffect = "import builtins, datetime, site\nbuiltins.classmethod = staticmethod" + start
	const failedImport = `
import site, sys
class Fail:
    def find_spec(self, name, path=None, target=None):
        if name == "_datetime": raise PermissionError(name)
sys.meta_path.insert(0, Fail())
sys.modules.pop("_datetime", None)` + start
	run := func(args ...string) (string, error) {
		cmd := exec.Command(python, args...)
		cmd.Env = pythonEnv(t, "DOPPEL_CLOCK=2026-01-05T23:59:59.9999999Z", "TZ=UTC")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	for name, args := range map[string][]string{
		"from startup":           {"-c", classes + subinterpreters},
		"after a cached call":    {"-S", "-c", calledBefore + classes},
		"after a subinterpreter": {"-S", "-c", subinterpreterFirst + classes},
		"in pure Python":         {"-S", "-c", pureClasses + classes},
	} {
		if out, err := run(args...); err != nil {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
	}
	for _, script := range []string{noEffect, failedImport} {
		if out, err := run("-W", "error", "-S", "-c", script); err == nil || !strings.Contains(out, "doppel cannot control datetime") || strings.Contains(out, "real clock") {
			t.Errorf("a Python that can't be patched must stop: %v\n%s", err, out)
		}
	}
}

func TestPythonShimAcceptsRealDatesThroughTheClass(t *testing.T) {
	t.Parallel()
	const script = `
import datetime, json
D, T, day = datetime.date, datetime.datetime, datetime.timedelta(1)
paris = datetime.timezone(datetime.timedelta(hours=1))
def real(cls):
    # The C class that database drivers use to make their values.
    return next(c for c in cls.__mro__ if type(c) is type)
date = real(D)(2026, 1, 5)
time = real(T)(2026, 1, 5, 9, tzinfo=datetime.timezone.utc)
calls = [(T, time, "astimezone", paris), (T, time, "date")]
for cls, value in (D, date), (T, time):
    calls += [(cls, value, "__add__", day), (cls, value, "__radd__", day), (cls, value, "__sub__", day), (cls, value, "__sub__", value), (cls, value, "replace", 2027)]
wrong = {}
for cls, value, name, *args in calls:
    want = getattr(value, name)(*args)
    try: got = getattr(cls, name)(value, *args)
    except TypeError as e: got = e
    if got != want or str(got) != str(want): wrong["%s.%s(%s)" % (real(cls).__name__, name, ", ".join(map(str, args)))] = str(got)
print(json.dumps(wrong))
`
	env := pythonEnv(t, "DOPPEL_CLOCK=2026-01-05T09:00:00Z")
	for call, got := range runPythonJSON(t, findPython(t), env, t.TempDir(), script) {
		t.Errorf("%s: %v", call, got)
	}
}

func TestPythonShimClockAndStep(t *testing.T) {
	python := findPython(t)
	dir := t.TempDir()
	const fixedScript = `
import datetime, email.utils, json, logging, pickle, sqlite3, time, warnings
record = logging.makeLogRecord({})
fmt = logging.Formatter("%(asctime)s", datefmt="%Y-%m-%d")
assert fmt.format(record) == time.strftime("%Y-%m-%d", time.localtime(record.created))
class UTCFormatter(logging.Formatter):
    converter = time.gmtime
assert UTCFormatter("%(asctime)s", datefmt="%Y-%m-%d").format(record) == "2026-01-05"
t0 = time.monotonic_ns()
time.sleep(0.02)
t1 = time.monotonic_ns()
dt = datetime.datetime.now(datetime.timezone.utc)
dt_naive = datetime.datetime.utcnow()
d_today = datetime.date.today()
explicit = datetime.datetime(2026, 1, 5, 9, 0, 0)
dt_next = dt + datetime.timedelta(days=1)
dt_date = dt.date()
class SubD(datetime.date):
    pass
class SubDT(datetime.datetime):
    pass
for proto in range(pickle.HIGHEST_PROTOCOL + 1):
    for obj in (dt, dt_naive, d_today, explicit, dt_next, dt_date, SubD.today(), SubDT.now()):
        assert pickle.loads(pickle.dumps(obj, protocol=proto)) == obj
con = sqlite3.connect(":memory:")
con.execute("CREATE TABLE t (ts TEXT, dt TIMESTAMP, d DATE)")
with warnings.catch_warnings():
    warnings.simplefilter("ignore", DeprecationWarning)
    con.execute("INSERT INTO t VALUES (?, ?, ?)", (dt.isoformat(), dt, d_today))
row = con.execute("SELECT ts FROM t").fetchone()[0]
print(json.dumps({
    "time_ns": time.time_ns(),
    "time": time.time(),
    "gm_year": time.gmtime().tm_year,
    "strftime": time.strftime("%Y-%m-%dT%H:%M:%S", time.gmtime()),
    "rfc2822": email.utils.formatdate(usegmt=True),
    "dt_iso": dt.isoformat(),
    "dt_naive": dt_naive.isoformat(),
    "date_today": d_today.isoformat(),
    "exact_dt": type(dt) is datetime.datetime and type(dt_next) is datetime.datetime,
    "exact_d": type(d_today) is datetime.date and type(dt_date) is datetime.date,
    "isinstance_dt": isinstance(dt, datetime.datetime) and isinstance(explicit, datetime.datetime),
    "isinstance_sub": isinstance(SubDT(2026, 1, 5), datetime.datetime) and isinstance(SubD(2026, 1, 5), datetime.date),
    "sub_not_parent": (not isinstance(dt, SubDT)) and (not isinstance(d_today, SubD)) and (not issubclass(datetime.datetime, SubDT)) and (not issubclass(datetime.date, SubD)),
    "sqlite_ts": row,
    "mono_moved": t1 > t0,
}))
`
	fixedEnv := pythonEnv(t, "DOPPEL_CLOCK=2026-01-05T09:00:00.250Z")
	got := runPythonJSON(t, python, fixedEnv, dir, fixedScript)
	if got["dt_iso"] != "2026-01-05T09:00:00.250000+00:00" || got["dt_naive"] != "2026-01-05T09:00:00.250000" {
		t.Fatalf("datetime mismatch: %+v", got)
	}
	if got["date_today"] != "2026-01-05" || got["sqlite_ts"] != "2026-01-05T09:00:00.250000+00:00" {
		t.Fatalf("date/sqlite mismatch: %+v", got)
	}
	if got["exact_dt"] != true || got["exact_d"] != true {
		t.Fatalf("exact datetime/date type check failed: %+v", got)
	}
	if got["isinstance_dt"] != true || got["isinstance_sub"] != true || got["sub_not_parent"] != true || got["mono_moved"] != true {
		t.Fatalf("isinstance/subclass/monotonic failed: %+v", got)
	}
	if got["rfc2822"] != "Mon, 05 Jan 2026 09:00:00 GMT" {
		t.Fatalf("email.utils.formatdate = %v", got["rfc2822"])
	}

	base := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	clk, err := clock.Stepped(base, time.Second, filepath.Join(dir, clock.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer clk.Close()

	const stepServer = `
import datetime, http.server, json, subprocess, sys, time
boot = int(time.time() * 1000)
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass
    def do_GET(self):
        now = int(time.time() * 1000)
        dt = datetime.datetime.now(datetime.timezone.utc).isoformat()
        child = int(subprocess.check_output([sys.executable, "-c", "import time; print(int(time.time() * 1000))"], text=True).strip())
        self.send_response(200)
        self.end_headers()
        self.wfile.write(json.dumps({"boot": boot, "now": now, "dt": dt, "child": child}).encode())
srv = http.server.HTTPServer(("127.0.0.1", 0), H)
print(srv.server_address[1], flush=True)
srv.serve_forever()
`
	if err := os.WriteFile(filepath.Join(dir, "step_srv.py"), []byte(stepServer), 0o644); err != nil {
		t.Fatal(err)
	}
	env := pythonEnv(t, "DOPPEL_SEED=s/run/1/app")
	for k, v := range clk.Env() {
		env = append(env, k+"="+v)
	}
	cmd := exec.Command(python, "step_srv.py")
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stderr = os.Stderr
	outPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	portLine, err := bufio.NewReader(outPipe).ReadString('\n')
	if err != nil {
		t.Fatalf("step server: %v", err)
	}
	go io.Copy(io.Discard, outPipe)
	srvURL := "http://127.0.0.1:" + strings.TrimSpace(portLine)
	client := &http.Client{Transport: clk.Transport(nil)}
	askStep := func(hdr string) map[string]any {
		req, _ := http.NewRequest("GET", srvURL+"/", nil)
		if hdr != "" {
			req.Header.Set(record.RequestHeader, hdr)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var v map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	atMS := func(n int64) float64 { return float64(base.Add(time.Duration(n) * time.Second).UnixMilli()) }
	r1 := askStep("2")
	if r1["boot"] != atMS(0) || r1["now"] != atMS(2) || r1["child"] != atMS(2) {
		t.Fatalf("request 2 step mismatch: %+v", r1)
	}
	r2 := askStep("5.w1")
	if r2["now"] != atMS(5) || r2["child"] != atMS(5) {
		t.Fatalf("delivery 5.w1 step mismatch: %+v", r2)
	}
	r3 := askStep("7.p2")
	if r3["now"] != atMS(7) || r3["child"] != atMS(7) {
		t.Fatalf("poll 7.p2 step mismatch: %+v", r3)
	}
}

func TestPythonShimRandomStreamsAndChildren(t *testing.T) {
	python := findPython(t)
	dir := t.TempDir()
	childSrc := `import json, os, random, secrets, sys, uuid
print(json.dumps({
    "mode": sys.argv[1],
    "rand": random.random(),
    "uuid": str(uuid.uuid4()),
    "tok": secrets.token_hex(8),
    "hash": hash("doppel"),
    "seed_env": os.environ.get("DOPPEL_SEED"),
}))
`
	if err := os.WriteFile(filepath.Join(dir, "child.py"), []byte(childSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	mainSrc := `import json, os, pickle, random, secrets, subprocess, sys, uuid
class SubRand(random.Random):
    def __init__(self):
        super().__init__()
random.seed(42)
seeded_explicit = [random.random(), random.randint(1, 1000)]
random.seed(None)
rng_unseeded = random.Random()
rng_seeded = random.Random(42)
for proto in (0, pickle.HIGHEST_PROTOCOL):
    assert pickle.loads(pickle.dumps(random.Random, protocol=proto)) is random.Random
    r_copy = pickle.loads(pickle.dumps(rng_unseeded, protocol=proto))
    assert (r_copy.random(), r_copy.gauss(0, 1)) == (rng_unseeded.random(), rng_unseeded.gauss(0, 1))
    rs_copy = pickle.loads(pickle.dumps(rng_seeded, protocol=proto))
    assert (rs_copy.random(), rs_copy.gauss(0, 1)) == (rng_seeded.random(), rng_seeded.gauss(0, 1))
    sub_rng = SubRand()
    assert sub_rng.__reduce__()[:2] == (SubRand, ())
    sub_copy = pickle.loads(pickle.dumps(sub_rng, protocol=proto))
    assert (sub_copy.random(), sub_copy.gauss(0, 1)) == (sub_rng.random(), sub_rng.gauss(0, 1))
restore_st = random.getstate()
expected_after_restore = (random.random(), random.gauss(0, 1))
for _ in range(300):
    _ = random.random()
    _ = random.getstate()
random.seed(123)
_ = random.random()
random.setstate(restore_st)
assert not random._inst._doppel_explicit, "setstate(stream_state) failed to return to stream mode"
actual_after_restore = (random.random(), random.gauss(0, 1))
assert actual_after_restore == expected_after_restore, f"stream restore mismatch: {actual_after_restore} vs {expected_after_restore}"
try:
    random.seed([])
    raise AssertionError("random.seed([]) unexpectedly succeeded")
except TypeError:
    assert not random._inst._doppel_explicit, "failed random.seed([]) detached _inst"
clone_rng = random.Random(0)
clone_rng.setstate(random.getstate())
assert clone_rng._doppel_explicit, "seeded Random.setstate(stream_state) unexpectedly entered stream mode"
clone_draw = clone_rng.random()
mod_draw = random.random()
assert clone_draw == mod_draw, f"clone look-ahead snapshot diverged from module draw: {clone_draw} vs {mod_draw}"
r_foreign = random.Random()
s5 = random.Random(5).getstate()
peek_mod = random.Random(0)
peek_mod.setstate(random.getstate())
exp_mod = peek_mod.random()
r_foreign.setstate(s5)
assert r_foreign._doppel_explicit, "unseeded Random.setstate(foreign_state) stayed aliased to stream"
assert r_foreign.random() == random.Random(5).random(), "detached foreign state did not replay seed 5"
assert random.random() == exp_mod, "foreign setstate mutated shared stream"
uclone = random.Random()
uclone.setstate(random.getstate())
assert uclone._doppel_explicit, "unseeded Random.setstate(module_state) stayed attached to module stream"
assert uclone.random() == random.random(), "unseeded clone look-ahead diverged from module draw"
ms = random.getstate()
ma = random.random()
random.Random().setstate(ms)
assert random.random() != ma, "unrelated unseeded Random().setstate() rewound module RNG"
r_bad = random.Random()
try:
    r_bad.setstate("bad")
    raise AssertionError("r_bad.setstate('bad') unexpectedly succeeded")
except (TypeError, ValueError):
    assert not r_bad._doppel_explicit, "invalid setstate detached stream-mode instance"
mod_st = random.getstate()
mod_draws1 = (random.random(), random.gauss(0, 1), random.getrandbits(32))
random.setstate(mod_st)
mod_draws2 = (random.random(), random.gauss(0, 1), random.getrandbits(32))
assert mod_draws1 == mod_draws2, f"module getstate/setstate mismatch: {mod_draws1} vs {mod_draws2}"
uuid_st = random.getstate()
u1 = str(uuid.uuid4())
ud1 = (random.random(), random.gauss(0, 1), random.getrandbits(32))
random.setstate(uuid_st)
u2 = str(uuid.uuid4())
ud2 = (random.random(), random.gauss(0, 1), random.getrandbits(32))
assert ud1 == ud2 and u1 != u2, f"random.setstate affected uuid or mismatched: u1={u1} u2={u2} ud1={ud1} ud2={ud2}"
p_rng_hex = pickle.dumps(rng_unseeded, protocol=pickle.HIGHEST_PROTOCOL).hex()
exp_rng = [rng_unseeded.random(), rng_unseeded.gauss(0, 1)]
p_inst_hex = pickle.dumps(random._inst, protocol=pickle.HIGHEST_PROTOCOL).hex()
exp_inst = [random.random(), random.gauss(0, 1)]
p_state_hex = pickle.dumps(random.getstate(), protocol=pickle.HIGHEST_PROTOCOL).hex()
plain_code = "import json, pickle, sys; r1 = pickle.loads(bytes.fromhex(sys.argv[1])); r2 = pickle.loads(bytes.fromhex(sys.argv[2])); st = pickle.loads(bytes.fromhex(sys.argv[3])); print(json.dumps({'r1': [r1.random(), r1.gauss(0, 1)], 'r2': [r2.random(), r2.gauss(0, 1)], 'st_is_tuple': type(st) is tuple}))"
plain_out = json.loads(subprocess.check_output([sys.executable, "-E", "-c", plain_code, p_rng_hex, p_inst_hex, p_state_hex], text=True))
assert plain_out["r1"] == exp_rng and plain_out["r2"] == exp_inst and plain_out["st_is_tuple"], f"plain python unpickle mismatch: {plain_out} vs {exp_rng} / {exp_inst}"
c1 = json.loads(subprocess.check_output([sys.executable, "child.py", "one"], text=True))
c2 = json.loads(subprocess.check_output([sys.executable, "child.py", "two"], text=True))
c_iter = json.loads(subprocess.check_output(iter([sys.executable, "child.py", "iter"]), text=True))
custom_env = dict(os.environ, DOPPEL_SEED="custom/key")
c3 = json.loads(subprocess.check_output([sys.executable, "child.py", "custom"], env=custom_env, text=True))
fork_val = None
if hasattr(os, "fork"):
    r_fd, w_fd = os.pipe()
    pid = os.fork()
    if pid == 0:
        os.close(r_fd)
        val = json.dumps({"uuid": str(uuid.uuid4()), "seed_env": os.environ.get("DOPPEL_SEED")}).encode()
        os.write(w_fd, val)
        os.close(w_fd)
        os._exit(0)
    os.close(w_fd)
    data = os.read(r_fd, 4096)
    os.close(r_fd)
    os.waitpid(pid, 0)
    fork_val = json.loads(data.decode())
print(json.dumps({
    "rand": random.random(),
    "randrange": random.randrange(1, 1000000),
    "uuid": str(uuid.uuid4()),
    "urandom": os.urandom(8).hex(),
    "secret": secrets.token_hex(8),
    "hash": hash("doppel"),
    "explicit": seeded_explicit,
    "c1": c1,
    "c2": c2,
    "c_iter": c_iter,
    "c3": c3,
    "fork": fork_val,
}))
`
	if err := os.WriteFile(filepath.Join(dir, "main.py"), []byte(mainSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(seed string) map[string]any {
		cmd := exec.Command(python, "main.py")
		cmd.Dir = dir
		cmd.Env = pythonEnv(t, "DOPPEL_SEED="+seed)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		var v map[string]any
		if err := json.Unmarshal(out, &v); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return v
	}
	a, b := run("s/app"), run("s/app")
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	if string(ab) != string(bb) {
		t.Fatalf("same seed diverged:\n%s\n%s", ab, bb)
	}
	c1 := a["c1"].(map[string]any)
	c2 := a["c2"].(map[string]any)
	cIter := a["c_iter"].(map[string]any)
	c3 := a["c3"].(map[string]any)
	if c1["uuid"] == c2["uuid"] || c2["uuid"] == cIter["uuid"] || c1["uuid"] == a["uuid"] {
		t.Fatalf("children collided with each other or parent: a=%v c1=%v c2=%v c_iter=%v", a["uuid"], c1["uuid"], c2["uuid"], cIter["uuid"])
	}
	if c3["seed_env"] != "custom/key" {
		t.Fatalf("caller DOPPEL_SEED was overwritten: %v", c3["seed_env"])
	}
	if runtime.GOOS != "windows" {
		fk := a["fork"].(map[string]any)
		if fk["uuid"] == a["uuid"] || fk["seed_env"] != "s/app/fork.1" {
			t.Fatalf("fork child stream mismatch: %v", fk)
		}
	}
	other := run("s/other")
	if other["uuid"] == a["uuid"] || other["hash"] == a["hash"] {
		t.Fatalf("other seed collided: a=%v other=%v", a, other)
	}
}

func TestPythonShimPerRequestAndFileStreams(t *testing.T) {
	python := findPython(t)
	dir := t.TempDir()
	helperSrc := `import uuid
def next_id():
    return str(uuid.uuid4())
`
	srvSrc := `import http.server, json, random, sys, uuid, wsgiref.simple_server
import helper

shared_rng = random.Random()
mode = sys.argv[1]
if mode == "http":
    class H(http.server.ThreadingHTTPServer):
        pass
    class Req(http.server.BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass
        def do_GET(self):
            seen = "Doppel-Request" in self.headers or "doppel-request" in self.headers
            if self.headers.get("X-SetState") == "1":
                st = shared_rng.getstate()
                _ = shared_rng.random()
                shared_rng.setstate(st)
            extra = self.headers.get("X-Extra") == "1"
            if extra:
                _ = uuid.uuid4()
                _ = random.gauss(0, 1)
            out = {"seen": seen, "here": str(uuid.uuid4()), "helper": helper.next_id(), "gauss": random.gauss(0, 1), "shared": shared_rng.random()}
            self.send_response(200)
            self.end_headers()
            self.wfile.write(json.dumps(out).encode())
    srv = H(("127.0.0.1", 0), Req)
    print(srv.server_address[1], flush=True)
    srv.serve_forever()
else:
    def app(environ, start_response):
        seen = "HTTP_DOPPEL_REQUEST" in environ
        if environ.get("HTTP_X_SETSTATE") == "1":
            st = shared_rng.getstate()
            _ = shared_rng.random()
            shared_rng.setstate(st)
        if environ.get("HTTP_X_EXTRA") == "1":
            _ = uuid.uuid4()
            _ = random.gauss(0, 1)
        out = {"seen": seen, "here": str(uuid.uuid4()), "helper": helper.next_id(), "gauss": random.gauss(0, 1), "shared": shared_rng.random()}
        start_response("200 OK", [("Content-Type", "application/json")])
        return [json.dumps(out).encode()]
    class QuietWSGI(wsgiref.simple_server.WSGIRequestHandler):
        def log_message(self, *args):
            pass
    srv = wsgiref.simple_server.make_server("127.0.0.1", 0, app, handler_class=QuietWSGI)
    print(srv.server_address[1], flush=True)
    srv.serve_forever()
`
	if err := os.WriteFile(filepath.Join(dir, "helper.py"), []byte(helperSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "srv.py"), []byte(srvSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	call := func(mode, streams, req1Header string, order ...string) []map[string]any {
		t.Helper()
		if len(order) == 0 {
			order = []string{"1", "2"}
		}
		cmd := exec.Command(python, "srv.py", mode)
		cmd.Dir = dir
		cmd.Env = pythonEnv(t, "DOPPEL_SEED=s/run/1/app", "DOPPEL_STREAMS="+streams)
		cmd.Stderr = os.Stderr
		outPipe, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { cmd.Process.Kill(); cmd.Wait() }()
		portLine, err := bufio.NewReader(outPipe).ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		go io.Copy(io.Discard, outPipe)
		u := "http://127.0.0.1:" + strings.TrimSpace(portLine)
		var out []map[string]any
		for _, n := range order {
			req, _ := http.NewRequest("GET", u+"/", nil)
			req.Header.Set(record.RequestHeader, n)
			if n == "1" && req1Header != "" {
				req.Header.Set(req1Header, "1")
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var v map[string]any
			if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
				resp.Body.Close()
				t.Fatal(err)
			}
			resp.Body.Close()
			if v["seen"] != false {
				t.Fatalf("%s/%s: handler saw Doppel-Request header: %+v", mode, streams, v)
			}
			out = append(out, v)
		}
		return out
	}

	for _, mode := range []string{"http", "wsgi"} {
		base := call(mode, "file", "")
		extra := call(mode, "file", "X-Extra")
		fileSetState := call(mode, "file", "X-SetState")
		fileRev := call(mode, "file", "", "2", "1")
		if base[0]["here"] == extra[0]["here"] {
			t.Fatalf("%s file mode: extra draw in srv.py should move srv.py draw", mode)
		}
		if base[0]["helper"] != extra[0]["helper"] {
			t.Fatalf("%s file mode: extra draw in srv.py moved helper.py draw: %v vs %v", mode, base[0]["helper"], extra[0]["helper"])
		}
		if base[1]["here"] != extra[1]["here"] || base[1]["helper"] != extra[1]["helper"] || base[1]["gauss"] != extra[1]["gauss"] || base[1]["shared"] != extra[1]["shared"] {
			t.Fatalf("%s file mode: extra draw in request 1 moved request 2: %v vs %v", mode, base[1], extra[1])
		}
		if base[1]["shared"] != fileSetState[1]["shared"] {
			t.Fatalf("%s file mode: shared_rng.setstate in request 1 moved request 2: %v vs %v", mode, base[1], fileSetState[1])
		}
		if base[0]["shared"] != fileRev[1]["shared"] || base[1]["shared"] != fileRev[0]["shared"] {
			t.Fatalf("%s file mode: shared Random() depended on request order: %v vs %v", mode, base, fileRev)
		}

		reqBase := call(mode, "request", "")
		reqExtra := call(mode, "request", "X-Extra")
		reqSetState := call(mode, "request", "X-SetState")
		reqRev := call(mode, "request", "", "2", "1")
		if reqBase[0]["helper"] == reqExtra[0]["helper"] {
			t.Fatalf("%s request mode: extra draw before helper should move helper", mode)
		}
		if reqBase[1]["here"] != reqExtra[1]["here"] || reqBase[1]["gauss"] != reqExtra[1]["gauss"] || reqBase[1]["shared"] != reqExtra[1]["shared"] {
			t.Fatalf("%s request mode: extra draw in request 1 moved request 2: %v vs %v", mode, reqBase[1], reqExtra[1])
		}
		if reqBase[1]["shared"] != reqSetState[1]["shared"] {
			t.Fatalf("%s request mode: shared_rng.setstate in request 1 moved request 2: %v vs %v", mode, reqBase[1], reqSetState[1])
		}
		if reqBase[0]["shared"] != reqRev[1]["shared"] || reqBase[1]["shared"] != reqRev[0]["shared"] || reqBase[0]["here"] != reqRev[1]["here"] {
			t.Fatalf("%s request mode: shared Random() depended on request order: %v vs %v", mode, reqBase, reqRev)
		}

		procBase := call(mode, "process", "")
		procExtra := call(mode, "process", "X-Extra")
		if procBase[1]["here"] == procExtra[1]["here"] || procBase[1]["gauss"] == procExtra[1]["gauss"] || procBase[1]["shared"] == procExtra[1]["shared"] {
			t.Fatalf("%s process mode: extra draw in request 1 should move request 2", mode)
		}
	}
}

func TestPythonShimFixedPID(t *testing.T) {
	python := findPython(t)
	dir := t.TempDir()
	const pidScript = `
import json, multiprocessing, os, subprocess, sys
child_script = """import json, os, sys
print(json.dumps({
    "pid": os.getpid(),
    "ppid": os.getppid(),
    "real": getattr(sys, "_doppel_real_pid", None),
    "env": os.environ.get("DOPPEL_INTERNAL_PARENT_PID"),
}))"""
child = json.loads(subprocess.check_output([sys.executable, "-c", child_script], text=True))
kill_self = None
if os.name != "nt":
    os.kill(os.getpid(), 0)
    os.killpg(os.getpgid(os.getpid()), 0)
    kill_self = True
print(json.dumps({
    "pid": os.getpid(),
    "real": getattr(sys, "_doppel_real_pid", None),
    "env": os.environ.get("DOPPEL_INTERNAL_PARENT_PID"),
    "kill_self": kill_self,
    "child": child,
}))
`
	a := runPythonJSON(t, python, pythonEnv(t, "DOPPEL_SEED=s/app"), dir, pidScript)
	b := runPythonJSON(t, python, pythonEnv(t, "DOPPEL_SEED=s/app"), dir, pidScript)
	pid := int(a["pid"].(float64))
	if pid != int(b["pid"].(float64)) {
		t.Fatalf("fixed pid differed: %v vs %v", a["pid"], b["pid"])
	}
	if pid <= 4194304 || pid >= 1077936128 || pid%4 == 0 {
		t.Fatalf("fixed pid %d outside expected non-real range", pid)
	}
	if a["env"] != nil {
		t.Fatalf("DOPPEL_INTERNAL_PARENT_PID leaked into parent os.environ: %v", a["env"])
	}
	child := a["child"].(map[string]any)
	if int(child["ppid"].(float64)) != pid || child["env"] != nil {
		t.Fatalf("child ppid=%v want %d (env=%v)", child["ppid"], pid, child["env"])
	}
	if int(child["pid"].(float64)) == pid {
		t.Fatalf("child got same fixed pid %d as parent", pid)
	}

	mpSrc := `import json, multiprocessing, os, sys
def worker(q):
    q.put({"pid": os.getpid(), "ppid": os.getppid(), "seed": os.environ.get("DOPPEL_SEED")})
if __name__ == "__main__":
    method = sys.argv[1]
    ctx = multiprocessing.get_context(None if method == "default" else method)
    q = ctx.Queue()
    p = ctx.Process(target=worker, args=(q,))
    p.start()
    p.join(timeout=15)
    assert p.exitcode == 0, f"exitcode={p.exitcode}"
    msg = q.get(timeout=5)
    print(json.dumps({"parent_pid": os.getpid(), "start_method": ctx.get_start_method(), "child": msg}))
`
	if err := os.WriteFile(filepath.Join(dir, "mp_pid.py"), []byte(mpSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	runMP := func(method string) map[string]any {
		cmd := exec.Command(python, "mp_pid.py", method)
		cmd.Dir = dir
		cmd.Env = pythonEnv(t, "DOPPEL_SEED=s/mp")
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("multiprocessing %s failed: %v\n%s\n%s", method, err, stdout.String(), stderr.String())
		}
		var v map[string]any
		if err := json.Unmarshal(stdout.Bytes(), &v); err != nil {
			t.Fatalf("%v\n%s", err, stdout.String())
		}
		return v
	}
	for _, method := range []string{"default", "spawn"} {
		mp1, mp2 := runMP(method), runMP(method)
		mp1JSON, _ := json.Marshal(mp1)
		mp2JSON, _ := json.Marshal(mp2)
		if string(mp1JSON) != string(mp2JSON) {
			t.Fatalf("multiprocessing %s pids diverged: %s vs %s", method, mp1JSON, mp2JSON)
		}
		mpChild := mp1["child"].(map[string]any)
		if int(mpChild["pid"].(float64)) == int(mp1["parent_pid"].(float64)) {
			t.Fatalf("multiprocessing %s child got parent pid: %+v", method, mp1)
		}
		if mp1["start_method"] != "forkserver" && int(mpChild["ppid"].(float64)) != int(mp1["parent_pid"].(float64)) {
			t.Fatalf("multiprocessing %s pid mismatch: %+v", method, mp1)
		}
		if mpChild["seed"] == "s/mp" {
			t.Fatalf("multiprocessing %s child inherited parent seed unchanged: %+v", method, mp1)
		}
	}
}

func TestPythonShimRoutingAndAppHost(t *testing.T) {
	python := findPython(t)
	dir := t.TempDir()
	a, err := certs.Load(filepath.Join(dir, "tls"))
	if err != nil {
		t.Fatal(err)
	}
	p, _ := startProxy(t)
	srv := probe(t, "probe")
	p.Route("doppel-fake-probe:80", strings.TrimPrefix(srv.URL, "http://"))
	addr, pem := tlsFake(t, a, "tlsfake", "api.stripe.com")
	p.Route("api.stripe.com:443", addr)
	caFile := filepath.Join(dir, "doppel-ca.pem")
	if err := os.WriteFile(caFile, pem, 0o644); err != nil {
		t.Fatal(err)
	}
	p.Trust(caFile)
	if err := p.AppHost("app.doppel.test"); err != nil {
		t.Fatal(err)
	}

	sockPath := appSocketPath(t)
	p.ReachApp(func(ctx context.Context) (net.Conn, error) {
		return dialTestAppSocket(ctx, sockPath)
	})
	ephemeral, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	appPort := ephemeral.Addr().(*net.TCPAddr).Port
	ephemeral.Close()
	appPortStr := strconv.Itoa(appPort)

	const appSrvScript = `
import errno, http.client, http.server, json, os, socket, sys, urllib.request
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass
    def do_GET(self):
        if self.path == "/inner":
            self.send_response(200)
            self.end_headers()
            self.wfile.write(b"inner " + self.headers.get("Host", "").encode())
            return
        c1 = http.client.HTTPConnection("127.0.0.1", int(os.environ["DOPPEL_PORT"]))
        c1.request("GET", "/inner")
        r1 = c1.getresponse().read().decode()
        c1.close()
        c2 = http.client.HTTPConnection("app.doppel.test", 80)
        c2.request("GET", "/inner")
        r2 = c2.getresponse().read().decode()
        c2.close()
        with urllib.request.urlopen("http://app.doppel.test/inner") as resp:
            r3 = resp.read().decode()
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        with opener.open("http://app.doppel.test/inner") as resp:
            r4 = resp.read().decode()
        conn = socket.create_connection(("app.doppel.test", 80), timeout=5)
        so_error = conn.getsockopt(socket.SOL_SOCKET, socket.SO_ERROR)
        raw_fd = conn.detach()
        det = socket.socket(socket.AF_INET, socket.SOCK_STREAM, fileno=raw_fd)
        det.settimeout(5)
        _ = det.getpeername()
        det.sendall(b"GET /inner HTTP/1.1\r\nHost: app.doppel.test\r\nConnection: close\r\n\r\n")
        chunks = bytearray()
        while chunk := det.recv(4096):
            chunks.extend(chunk)
        det.close()
        r5 = chunks.decode().split("\r\n\r\n", 1)[1]
        port = int(os.environ["DOPPEL_PORT"])
        second_eaddrinuse = False
        second_addr_clear = False
        s2 = socket.socket()
        try:
            s2.bind(("127.0.0.1", port))
        except OSError as exc:
            second_eaddrinuse = exc.errno == errno.EADDRINUSE
            try:
                second_addr_clear = s2.getsockname()[1] != port
            except OSError:
                second_addr_clear = True
        finally:
            s2.close()
        af6_eaddrnotavail = True
        if socket.has_ipv6:
            try:
                s3 = socket.socket(socket.AF_INET6)
            except OSError:
                s3 = None
            if s3 is not None:
                try:
                    s3.bind(("::1", port))
                    af6_eaddrnotavail = False
                except OSError as exc:
                    af6_eaddrnotavail = exc.errno == errno.EADDRNOTAVAIL
                finally:
                    s3.close()
        self.send_response(200)
        self.end_headers()
        self.wfile.write(json.dumps({
            "port": r1,
            "host": r2,
            "urllib": r3,
            "direct": r4,
            "detach": r5,
            "so_error": so_error,
            "second_eaddrinuse": second_eaddrinuse,
            "second_addr_clear": second_addr_clear,
            "af6_eaddrnotavail": af6_eaddrnotavail,
        }).encode())
srv = http.server.ThreadingHTTPServer(("127.0.0.1", int(os.environ["DOPPEL_PORT"])), H)
print("READY", flush=True)
srv.serve_forever()
`
	appCmd := exec.Command(python, "-c", appSrvScript)
	appEnv := pythonEnv(t, "DOPPEL_APP_SOCKET="+sockPath, "DOPPEL_PORT="+appPortStr)
	for k, v := range p.AppEnv() {
		appEnv = append(appEnv, k+"="+v)
	}
	appCmd.Env = appEnv
	appCmd.Stderr = os.Stderr
	outPipe, err := appCmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := appCmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { appCmd.Process.Kill(); appCmd.Wait() })
	line, err := bufio.NewReader(outPipe).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "READY" {
		t.Fatalf("app server failed: %q %v", line, err)
	}
	go io.Copy(io.Discard, outPipe)

	if ln, err := net.Listen("tcp", "127.0.0.1:"+appPortStr); err == nil {
		ln.Close()
	} else {
		t.Fatalf("python app bound TCP port %s instead of DOPPEL_APP_SOCKET: %v", appPortStr, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(c context.Context, _, _ string) (net.Conn, error) {
			return dialTestAppSocket(c, sockPath)
		},
	}}
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://127.0.0.1:"+appPortStr+"/outer", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("dial DOPPEL_APP_SOCKET: %v", err)
	}
	var appGot map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&appGot); err != nil {
		resp.Body.Close()
		t.Fatal(err)
	}
	resp.Body.Close()
	if appGot["port"] != "inner 127.0.0.1:"+appPortStr || appGot["host"] != "inner app.doppel.test" || appGot["urllib"] != "inner app.doppel.test" || appGot["direct"] != "inner app.doppel.test" || appGot["detach"] != "inner app.doppel.test" {
		t.Fatalf("app self-call mismatch: %+v", appGot)
	}
	if appGot["so_error"] != float64(0) || appGot["second_eaddrinuse"] != true || appGot["second_addr_clear"] != true || appGot["af6_eaddrnotavail"] != true {
		t.Fatalf("app socket bind/getsockopt check failed: %+v", appGot)
	}

	const clientScript = `
import http.client, json, socket, ssl, urllib.request
out = {}
with urllib.request.urlopen("http://doppel-fake-probe/u") as r:
    out["urllib_fake"] = r.read().decode()
c = http.client.HTTPConnection("doppel-fake-probe", 80)
c.request("POST", "/direct", body="hi")
out["httpclient_fake"] = c.getresponse().read().decode()
c.close()
with urllib.request.urlopen("https://api.stripe.com/v1/customers") as r:
    out["https_real"] = r.read().decode()
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
ctx.check_hostname = True
ctx.verify_mode = ssl.CERT_REQUIRED
with urllib.request.urlopen("https://api.stripe.com/v1/customers", context=ctx) as r:
    out["https_custom_ctx"] = r.read().decode()
ws = ctx.wrap_socket(socket.socket(), server_hostname="api.stripe.com")
ws.settimeout(5)
ws.connect(("api.stripe.com", 443))
ws.sendall(b"GET /v1/customers HTTP/1.1\r\nHost: api.stripe.com\r\nConnection: close\r\n\r\n")
ws_chunks = bytearray()
while chunk := ws.recv(4096):
    ws_chunks.extend(chunk)
ws.close()
out["tls_wrap_before_connect"] = ws_chunks.decode().split("\r\n\r\n", 1)[1]
s = socket.create_connection(("doppel-fake-probe", 80), timeout=5)
s.sendall(b"GET /raw HTTP/1.1\r\nHost: doppel-fake-probe\r\nConnection: close\r\n\r\n")
raw = bytearray()
while chunk := s.recv(4096):
    raw.extend(chunk)
s.close()
out["raw_fake"] = raw.decode().split("\r\n\r\n", 1)[1]
for name, url in [("blocked", "http://blocked.example.test/x"), ("app_host", "http://app.doppel.test/x")]:
    try:
        urllib.request.urlopen(url)
        out[name] = "connected"
    except Exception as e:
        out[name] = str(e)
try:
    dc = http.client.HTTPConnection("blocked-direct.example.test", 80, timeout=5)
    dc.request("GET", "/x")
    out["blocked_direct"] = "connected"
    dc.close()
except Exception as e:
    out["blocked_direct"] = str(e)
try:
    bws = ctx.wrap_socket(socket.socket(), server_hostname="blocked-tls.example.test")
    bws.settimeout(5)
    bws.connect(("blocked-tls.example.test", 443))
    out["blocked_tls"] = "connected"
    bws.close()
except Exception as e:
    out["blocked_tls"] = str(e)
print(json.dumps(out))
`
	for _, extraNoProxy := range []string{"", "NO_PROXY=*", "NO_PROXY=" + outbound.NoProxy + ",doppel-fake-probe,app.doppel.test"} {
		cEnv := pythonEnv(t)
		for k, v := range p.Env() {
			cEnv = append(cEnv, k+"="+v)
		}
		if extraNoProxy != "" {
			cEnv = append(cEnv, extraNoProxy, "no_proxy="+strings.TrimPrefix(extraNoProxy, "NO_PROXY="))
		}
		got := runPythonJSON(t, python, cEnv, dir, clientScript)
		if got["urllib_fake"] != "probe GET doppel-fake-probe /u" ||
			got["httpclient_fake"] != "probe POST doppel-fake-probe /direct" ||
			got["raw_fake"] != "probe GET doppel-fake-probe /raw" {
			t.Fatalf("%q stable host mismatch: %+v", extraNoProxy, got)
		}
		if got["https_real"] != "tlsfake HTTP/1.1 api.stripe.com /v1/customers" ||
			got["https_custom_ctx"] != "tlsfake HTTP/1.1 api.stripe.com /v1/customers" ||
			got["tls_wrap_before_connect"] != "tlsfake HTTP/1.1 api.stripe.com /v1/customers" {
			t.Fatalf("%q real host HTTPS mismatch: %+v", extraNoProxy, got)
		}
		if !strings.Contains(fmt.Sprint(got["app_host"]), "DOPPEL_APP_URL") && !strings.Contains(fmt.Sprint(got["app_host"]), "403") {
			t.Fatalf("%q non-app app.host was not blocked: %+v", extraNoProxy, got)
		}
		if got["blocked"] == "connected" || got["blocked_direct"] == "connected" || got["blocked_tls"] == "connected" {
			t.Fatalf("%q external host was not blocked: %+v", extraNoProxy, got)
		}
	}
	hosts := p.Hosts()
	if !slices.Contains(hosts, "blocked.example.test:80") || !slices.Contains(hosts, "blocked-direct.example.test:80") || !slices.Contains(hosts, "blocked-tls.example.test:443") {
		t.Fatalf("blocked hosts missing expected hosts: %v", hosts)
	}

	asyncSockPath := appSocketPath(t)
	asyncEphemeral, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	asyncPort := asyncEphemeral.Addr().(*net.TCPAddr).Port
	asyncEphemeral.Close()
	const asyncAndDetachScript = `
import asyncio, errno, gc, json, os, socket, threading, time
port = int(os.environ["DOPPEL_PORT"])
loop = asyncio.SelectorEventLoop()
async_counts = []
try:
    async def check_async():
        for h in (None, "localhost"):
            srv = await loop.create_server(asyncio.Protocol, host=h, port=port)
            async_counts.append(len(srv.sockets))
            srv.close()
            await srv.wait_closed()
    loop.run_until_complete(check_async())
finally:
    loop.close()

srv = socket.socket()
srv.bind(("127.0.0.1", port))
srv.listen(1)
received = []
def accept_one():
    conn, _ = srv.accept()
    conn.settimeout(5)
    buf = bytearray()
    while True:
        chunk = conn.recv(4096)
        if not chunk:
            break
        buf.extend(chunk)
    conn.close()
    received.append(buf.decode())
th = threading.Thread(target=accept_one, daemon=True)
th.start()
c = socket.create_connection(("127.0.0.1", port), timeout=5)
raw_fd = c.detach()
det = socket.socket(socket.AF_INET, socket.SOCK_STREAM, fileno=raw_fd)
det.sendall(b"ping")
det.close()
th.join(timeout=5)
srv.close()

def rebind_port():
    for _ in range(40):
        cand = socket.socket()
        try:
            cand.bind(("127.0.0.1", port))
            return cand
        except OSError:
            cand.close()
            time.sleep(0.025)
    raise AssertionError("app port stayed occupied")

def recv_all(sock):
    buf = bytearray()
    while True:
        chunk = sock.recv(4096)
        if not chunk:
            break
        buf.extend(chunk)
    return buf.decode()

srv2 = rebind_port()
srv2.listen(1)
fd1 = srv2.fileno()
fd2 = srv2.detach()
assert fd1 == fd2, f"detach fd {fd2} != fileno {fd1}"
ds = socket.socket(fileno=fd2)
ds.settimeout(5)
handoff1 = []
def accept_handoff1():
    conn, _ = ds.accept()
    assert isinstance(conn.getsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY), int)
    assert conn.getsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 0) == 0
    conn.settimeout(5)
    handoff1.append(recv_all(conn))
    conn.close()
t1 = threading.Thread(target=accept_handoff1, daemon=True)
t1.start()
cli1 = socket.create_connection(("127.0.0.1", port), timeout=5)
cli1.sendall(b"handoff1")
cli1.close()
t1.join(timeout=5)
ds.close()

srv3 = rebind_port()
fd3 = srv3.detach()
ds3 = socket.socket(fileno=fd3)
ds3.settimeout(5)
ds3.listen(1)
handoff2 = []
def accept_handoff2():
    conn, _ = ds3.accept()
    conn.settimeout(5)
    handoff2.append(recv_all(conn))
    conn.close()
t2 = threading.Thread(target=accept_handoff2, daemon=True)
t2.start()
cli2 = socket.create_connection(("127.0.0.1", port), timeout=5)
cli2.sendall(b"handoff2")
cli2.close()
t2.join(timeout=5)
ds3.close()

def leak_listener():
    leaked = socket.socket()
    leaked.bind(("127.0.0.1", port))
leak_listener()
gc.collect()
rebound = rebind_port()
rebound.close()

def leak_cyclic_listener():
    leaked = socket.socket()
    leaked.bind(("127.0.0.1", port))
    leaked._self_cycle = leaked
old_thresh = gc.get_threshold()
try:
    gc.disable()
    leak_cyclic_listener()
    gc.enable()
    gc.set_threshold(1, 1, 1)
    rebound_cyclic = rebind_port()
    rebound_cyclic.close()
finally:
    gc.set_threshold(*old_thresh)
    gc.enable()

timeout_handoff = []
try:
    socket.setdefaulttimeout(0.05)
    srv_t = rebind_port()
    srv_t.listen(1)
    fd_t1 = srv_t.detach()
    time.sleep(0.15)
    ds_t = socket.socket(fileno=fd_t1)
    ds_t.settimeout(5)
    def accept_t():
        conn, _ = ds_t.accept()
        conn.settimeout(5)
        timeout_handoff.append(recv_all(conn))
        conn.close()
    t_to = threading.Thread(target=accept_t, daemon=True)
    t_to.start()
    cli_t = socket.create_connection(("127.0.0.1", port), timeout=5)
    cli_t.sendall(b"timeout_ok")
    cli_t.close()
    t_to.join(timeout=5)
    fd_t2 = ds_t.detach()
    socket.close(fd_t2)
    srv_after_sclose = rebind_port()
    srv_after_sclose.close()
finally:
    socket.setdefaulttimeout(None)

gc_cli_received = []
srv_gc = rebind_port()
srv_gc.listen(1)
def accept_gc_cli():
    conn, _ = srv_gc.accept()
    conn.settimeout(5)
    gc_cli_received.append(recv_all(conn))
    conn.close()
t_gc = threading.Thread(target=accept_gc_cli, daemon=True)
t_gc.start()
def leak_cli():
    c = socket.create_connection(("127.0.0.1", port), timeout=5)
    c.sendall(b"gc_cli")
leak_cli()
gc.collect()
t_gc.join(timeout=5)
assert not t_gc.is_alive(), "unclosed client delegate leaked pipe pump across GC"
srv_gc.close()

cyclic_cli_received = []
srv_cyc = rebind_port()
srv_cyc.listen(1)
def accept_cyclic_cli():
    conn, _ = srv_cyc.accept()
    conn.settimeout(5)
    cyclic_cli_received.append(recv_all(conn))
    conn.close()
t_cyc = threading.Thread(target=accept_cyclic_cli, daemon=True)
t_cyc.start()
def leak_cyclic_cli():
    c = socket.create_connection(("127.0.0.1", port), timeout=5)
    c._self_cycle = c
    for _ in range(8):
        c.sendall(b"cyc")
cyc_thresh = gc.get_threshold()
try:
    gc.disable()
    leak_cyclic_cli()
    gc.enable()
    gc.set_threshold(1, 1, 1)
    gc.collect()
    t_cyc.join(timeout=5)
finally:
    gc.set_threshold(*cyc_thresh)
    gc.enable()
assert not t_cyc.is_alive(), "cyclic client delegate deadlocked or leaked pipe pump across GC"
srv_cyc.close()

s_pre = rebind_port()
pre_refused = False
try:
    socket.create_connection(("127.0.0.1", port), timeout=1).close()
except ConnectionRefusedError:
    pre_refused = True
pre_eaddrinuse = False
s_dup = socket.socket()
try:
    s_dup.bind(("127.0.0.1", port))
except OSError as exc:
    pre_eaddrinuse = exc.errno == errno.EADDRINUSE
finally:
    s_dup.close()
    s_pre.close()
assert pre_refused and pre_eaddrinuse, f"pre-listen readiness/lock check failed: refused={pre_refused} eaddrinuse={pre_eaddrinuse}"

half_srv_got = []
half_cli_got = []
srv_h = rebind_port()
srv_h.listen(1)
def accept_half():
    conn, _ = srv_h.accept()
    conn.settimeout(5)
    conn.sendall(b"hello\n")
    conn.shutdown(socket.SHUT_WR)
    half_srv_got.append(recv_all(conn))
    conn.close()
t_h = threading.Thread(target=accept_half, daemon=True)
t_h.start()
cli_h = socket.create_connection(("127.0.0.1", port), timeout=5)
cli_h.settimeout(5)
greeting = bytearray()
while not greeting.endswith(b"\n"):
    ch = cli_h.recv(1)
    assert ch, f"unexpected early EOF before greeting: {greeting!r}"
    greeting.extend(ch)
half_cli_got.append(greeting.decode())
cli_h.sendall(b"world")
cli_h.close()
t_h.join(timeout=5)
srv_h.close()

pump_resilient = True
if os.name == "nt":
    pump_resilient = False
    srv_p = rebind_port()
    srv_p.listen(1)
    injected_done = threading.Event()
    orig_start = threading.Thread.start
    def faulty_start(self, *args, **kwargs):
        cur_target = getattr(threading.current_thread(), "_target", None)
        tgt = getattr(self, "_target", None)
        if getattr(cur_target, "__name__", "") == "_accept_loop" and getattr(tgt, "__name__", "") == "_sock_to_pipe":
            threading.Thread.start = orig_start
            injected_done.set()
            raise RuntimeError("injected")
        return orig_start(self, *args, **kwargs)
    threading.Thread.start = faulty_start
    try:
        c_bad = socket.create_connection(("127.0.0.1", port), timeout=5)
        assert injected_done.wait(timeout=5), "failed to inject pump start failure"
        c_bad.close()
    finally:
        threading.Thread.start = orig_start
    survivor_got = []
    def accept_survivor():
        conn, _ = srv_p.accept()
        conn.settimeout(5)
        res = recv_all(conn)
        conn.close()
        survivor_got.append(res)
    t_s = threading.Thread(target=accept_survivor, daemon=True)
    t_s.start()
    c_good = socket.create_connection(("127.0.0.1", port), timeout=5)
    c_good.sendall(b"survived")
    c_good.close()
    t_s.join(timeout=5)
    srv_p.close()
    pump_resilient = (survivor_got == ["survived"])

gai_ok = True
if os.name == "nt":
    infos = socket.getaddrinfo("localhost", port)
    gai_ok = len(infos) > 0 and all(info[1] == 0 and info[2] == 0 for info in infos)

try:
    socket.getaddrinfo("localhost", port, 0, socket.SOCK_STREAM, 0, socket.AI_NUMERICHOST)
    numeric_err = False
except socket.gaierror:
    numeric_err = True

print(json.dumps({
    "async_counts": async_counts,
    "detached_received": received[0] if received else None,
    "handoff1": handoff1[0] if handoff1 else None,
    "handoff2": handoff2[0] if handoff2 else None,
    "timeout_handoff": timeout_handoff[0] if timeout_handoff else None,
    "gc_cli": gc_cli_received[0] if gc_cli_received else None,
    "cyc_cli": cyclic_cli_received[0] if cyclic_cli_received else None,
    "half_srv": half_srv_got[0] if half_srv_got else None,
    "half_cli": half_cli_got[0] if half_cli_got else None,
    "pump_resilient": pump_resilient,
    "gai_ok": gai_ok,
    "numeric_err": numeric_err,
}))
`
	asyncEnv := pythonEnv(t, "DOPPEL_APP_SOCKET="+asyncSockPath, "DOPPEL_PORT="+strconv.Itoa(asyncPort))
	asyncGot := runPythonJSON(t, python, asyncEnv, dir, asyncAndDetachScript)
	if fmt.Sprint(asyncGot["async_counts"]) != "[1 1]" || asyncGot["detached_received"] != "ping" || asyncGot["handoff1"] != "handoff1" || asyncGot["handoff2"] != "handoff2" || asyncGot["timeout_handoff"] != "timeout_ok" || asyncGot["gc_cli"] != "gc_cli" || asyncGot["cyc_cli"] != "cyccyccyccyccyccyccyccyc" || asyncGot["half_srv"] != "world" || asyncGot["half_cli"] != "hello\n" || asyncGot["pump_resilient"] != true || asyncGot["gai_ok"] != true || asyncGot["numeric_err"] != true {
		t.Fatalf("asyncio dual-stack, detached listener handoff, GC, or gai check failed: %+v", asyncGot)
	}
}

func TestPythonShimChainsExistingSitecustomize(t *testing.T) {
	python := findPython(t)
	dir := t.TempDir()
	extraDir := filepath.Join(dir, "extra")
	if err := os.MkdirAll(extraDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extraDir, "sitecustomize.py"), []byte("import os\nos.environ['DOPPEL_TEST_CHAINED'] = 'yes'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pyPath, err := PythonPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(python, "-c", "import datetime, json, os; print(json.dumps({'chained': os.environ.get('DOPPEL_TEST_CHAINED'), 'now': datetime.datetime.now(datetime.timezone.utc).isoformat()}))")
	cmd.Env = append(os.Environ(), "PYTHONPATH="+pyPath+string(os.PathListSeparator)+extraDir, "DOPPEL_CLOCK=2026-01-05T09:00:00Z")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	var got map[string]string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if got["chained"] != "yes" || got["now"] != "2026-01-05T09:00:00+00:00" {
		t.Fatalf("chaining mismatch: %+v", got)
	}
}
