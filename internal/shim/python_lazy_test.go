package shim

import (
	"encoding/json"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const pythonShimModeVar = "DOPPEL_INTERNAL_PYTHON_SHIM"

func pythonShimEnv(t *testing.T, mode string, extra ...string) []string {
	t.Helper()
	vars := []string{
		"DOPPEL_CLOCK=2026-01-05T09:00:00.000Z",
		"DOPPEL_CLOCK_BASE=2026-01-05T09:00:00.000Z",
		"DOPPEL_SEED=s/app",
		"DOPPEL_STREAMS=file",
		"DOPPEL_OUTBOUND_PROXY=http://127.0.0.1:9",
		"DOPPEL_APP_SOCKET=" + appSocketPath(t),
		"DOPPEL_PORT=18080",
		pythonShimModeVar + "=" + mode,
	}
	return pythonEnv(t, append(vars, extra...)...)
}

func pythonJSONValue(t *testing.T, env []string, script string) any {
	t.Helper()
	got := runPythonJSON(t, findPython(t), env, t.TempDir(), script)
	return got["value"]
}

func TestPythonShimLoadsModulesOnDemand(t *testing.T) {
	const script = `
import json, sys
print(json.dumps({"value": sorted(sys.modules)}))
`
	names := func(v any) []string {
		var out []string
		for _, item := range v.([]any) {
			out = append(out, item.(string))
		}
		return out
	}
	plain := names(pythonJSONValue(t, pythonEnv(t), script))
	lazy := names(pythonJSONValue(t, pythonShimEnv(t, "lazy"), script))
	var added []string
	for _, name := range lazy {
		if !slices.Contains(plain, name) {
			added = append(added, name)
		}
	}
	for _, name := range added {
		switch name {
		case "_collections", "_thread", "_weakref", "errno", "stat", "time":
		default:
			t.Errorf("the shim loaded %s at startup; modules it added: %v", name, added)
		}
	}
	for _, name := range []string{"socket", "ssl", "subprocess", "http.server", "random", "datetime", "sqlite3"} {
		if slices.Contains(plain, name) {
			t.Skipf("this interpreter loads %s by itself", name)
		}
	}
	eager := names(pythonJSONValue(t, pythonShimEnv(t, "eager"), script))
	for _, name := range []string{"socket", "ssl", "subprocess", "http.server", "random", "datetime"} {
		if !slices.Contains(eager, name) {
			t.Errorf("eager mode did not load %s", name)
		}
	}
}

const pythonPatchState = `
import builtins, datetime, http.server, json, os, random, socket, sqlite3, ssl, subprocess, sys, time, uuid, warnings

warnings.simplefilter("ignore")

def name(obj):
    return getattr(obj, "__qualname__", repr(obj)).rsplit(".", 1)[-1]

state = {
    "sslsocket_mro": [c.__module__ + "." + name(c) for c in ssl.SSLSocket.__mro__],
    "ssl_binds_patched_socket": ssl.socket is socket.socket,
    "sslsocket_derives_patched_socket": issubclass(ssl.SSLSocket, socket.socket),
    "ssl_create_connection": ssl.create_connection is socket.create_connection,
    "socket": [name(socket.socket), name(socket.getaddrinfo), name(socket.getfqdn), name(getattr(socket, "close", None)), name(os.close)],
    "ssl": [name(getattr(ssl.SSLContext, n)) for n in ("wrap_socket", "wrap_bio", "load_default_certs", "set_default_verify_paths")]
    + [name(ssl.SSLSocket.connect), name(ssl.SSLSocket.connect_ex)],
    "http": [name(getattr(http.server.BaseHTTPRequestHandler, n)) for n in ("parse_request", "handle_one_request", "handle", "finish")],
    "popen": name(subprocess.Popen.__init__),
    "loaders": {},
    "import": [type(builtins.__import__).__name__, builtins.__import__.__name__],
    "now": [datetime.datetime.now(datetime.timezone.utc).isoformat(), datetime.date.today().isoformat(), time.time()],
    "datetime": [
        name(type(datetime.datetime.now())),
        isinstance(datetime.datetime.__mro__[1](2026, 1, 1), datetime.datetime),
        name(type(datetime.datetime.now() + datetime.timedelta(days=1))),
        len(datetime.datetime.__mro__),
        len(datetime.date.__mro__),
    ],
    "random": [random.random(), random.randint(0, 10**9), os.urandom(8).hex(), str(uuid.uuid4()), random.Random().random(), name(type(random._inst)), len(random.Random.__mro__)],
    "pid": [os.getpid(), os.getppid() > 0],
}
if os.name != "nt":
    import _posixsubprocess
    state["fork_exec"] = [name(_posixsubprocess.fork_exec), subprocess._fork_exec is _posixsubprocess.fork_exec, name(os.posix_spawn)]
for mod in ("datetime", "random", "subprocess", "http.server", "socket", "ssl", "sqlite3.dbapi2"):
    m = sys.modules[mod]
    state["loaders"][mod] = [type(m.__spec__.loader).__name__, getattr(m, "__loader__", m.__spec__.loader) is m.__spec__.loader]

conn = sqlite3.connect(":memory:")
conn.execute("create table t(a, b, c, d)")
real_datetime, real_date = datetime.datetime.__mro__[1], datetime.date.__mro__[1]
conn.execute("insert into t values (?, ?, ?, ?)", (datetime.datetime.now(), real_datetime(2026, 1, 2, 3, 4, 5), datetime.date.today(), real_date(2026, 1, 2)))
state["sqlite"] = [list(conn.execute("select * from t").fetchone()), name(sqlite3.register_adapter), name(sqlite3.dbapi2.register_adapter)]

child = subprocess.run([sys.executable, "-c", "import os, random; print(os.getpid(), os.getppid(), random.random(), os.environ['DOPPEL_SEED'])"], capture_output=True, text=True, check=True)
state["child"] = child.stdout.split()
print(json.dumps({"value": state}))
`

func TestPythonShimPatchStateMatchesEagerLoading(t *testing.T) {
	orders := map[string]string{
		"all at once":          "",
		"socket then ssl":      "import socket, ssl",
		"ssl first":            "import ssl",
		"from ssl":             "from ssl import SSLSocket, SSLContext",
		"http.client":          "import http.client",
		"urllib.request":       "import urllib.request",
		"asyncio":              "import asyncio",
		"sqlite3 first":        "import sqlite3",
		"sqlite3 dbapi2 first": "import sqlite3.dbapi2",
		"datetime then sqlite": "import datetime, sqlite3",
		"subprocess first":     "import subprocess",
		"posixsubprocess":      "import os\nif os.name != 'nt':\n    import _posixsubprocess\nimport subprocess",
		"http.server first":    "from http.server import BaseHTTPRequestHandler",
		"importlib":            "import importlib\nfor n in ('ssl', 'random', 'datetime', 'socket'):\n    importlib.import_module(n)",
		"use before the rest":  "import socket\ns = socket.socket()\ns.close()\nimport random\nrandom.seed(7)\nrandom.seed()",
		"threads": `
import threading
gate = threading.Barrier(8)
failures = []
def load(mod):
    gate.wait()
    try:
        __import__(mod)
    except BaseException as exc:
        failures.append(repr(exc))
threads = [threading.Thread(target=load, args=(m,)) for m in ("ssl", "socket", "http.client", "asyncio", "sqlite3", "subprocess", "random", "http.server")]
for th in threads:
    th.start()
for th in threads:
    th.join()
assert not failures, failures
`,
	}
	want := pythonJSONValue(t, pythonShimEnv(t, "eager"), pythonPatchState).(map[string]any)
	if want["ssl_binds_patched_socket"] != false || want["sslsocket_derives_patched_socket"] != false {
		t.Fatalf("eager mode derived SSLSocket from the patched socket class: %v", want["sslsocket_mro"])
	}
	if runtime.GOOS != "windows" {
		if fe := want["fork_exec"].([]any); fe[0] != "_doppel_fork_exec" || fe[1] != false {
			t.Fatalf("eager mode fork_exec = %v, want subprocess on the original", fe)
		}
	}
	for mod, loader := range want["loaders"].(map[string]any) {
		if l := loader.([]any); strings.Contains(l[0].(string), "Patch") || l[1] != true {
			t.Fatalf("%s kept the shim's loader: %v", mod, l)
		}
	}
	if imp := want["import"].([]any); imp[0] != "builtin_function_or_method" || imp[1] != "__import__" {
		t.Fatalf("builtins.__import__ = %v", imp)
	}
	for label, prelude := range orders {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			runs := 1
			if label == "threads" {
				runs = 6
			}
			for range runs {
				for _, mode := range []string{"lazy", "eager"} {
					got := pythonJSONValue(t, pythonShimEnv(t, mode), prelude+"\n"+pythonPatchState).(map[string]any)
					if !reflect.DeepEqual(got, want) {
						a, _ := json.MarshalIndent(got, "", " ")
						b, _ := json.MarshalIndent(want, "", " ")
						t.Fatalf("%s mode differs from eager loading\ngot  %s\nwant %s", mode, a, b)
					}
				}
			}
		})
	}
}

func TestPythonShimRetriesPatchAfterFailedImport(t *testing.T) {
	const script = `
import builtins, json, sys

sys.modules["_ssl"] = None
try:
    import ssl
    raise SystemExit("ssl imported without _ssl")
except ImportError:
    pass
during = [type(builtins.__import__).__name__, "ssl" in sys.modules]
del sys.modules["_ssl"]
import socket, ssl
print(json.dumps({"value": [during, ssl.socket is socket.socket, issubclass(ssl.SSLSocket, socket.socket),
    ssl.SSLContext.wrap_socket.__name__, type(builtins.__import__).__name__, type(ssl.__spec__.loader).__name__]}))
`
	got := pythonJSONValue(t, pythonShimEnv(t, "lazy"), script)
	want := []any{[]any{"builtin_function_or_method", false}, false, false, "_doppel_wrap_socket", "builtin_function_or_method", "SourceFileLoader"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after a failed ssl import: got %v, want %v", got, want)
	}
}

func TestPythonShimPatchesModuleFoundByAnotherFinder(t *testing.T) {
	const script = `
import importlib.machinery, json, sys

class Front:
    def find_spec(self, name, path=None, target=None):
        if name == "random":
            return importlib.machinery.PathFinder.find_spec(name, path)
        return None

sys.meta_path.insert(0, Front())
import random
import colorsys
print(json.dumps({"value": ["_DoppelRandom" in random.Random.seed.__qualname__, random.random()]}))
`
	got := pythonJSONValue(t, pythonShimEnv(t, "lazy"), script)
	want := pythonJSONValue(t, pythonShimEnv(t, "eager"), "import json, random\nprint(json.dumps({'value': [True, random.random()]}))")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("module found by another finder: got %v, want %v", got, want)
	}
}

func TestPythonShimClockParserMatchesPattern(t *testing.T) {
	const script = `
import json, re, sys

shim = sys.modules["sitecustomize"]
pattern = re.compile(shim._RFC3339_PATTERN)

def reference(s):
    if not s:
        return None
    m = pattern.match(s)
    if not m:
        return None
    y, mo, d, h, mi, sec = (int(m.group(i)) for i in range(1, 7))
    if mo < 1 or mo > 12 or d < 1 or d > 31 or h > 23 or mi > 59 or sec > 60:
        return None
    frac = m.group(7) or ""
    nsec = int((frac + "000000000")[:9])
    offset = 0
    if m.group(8):
        sign = -1 if m.group(8) == "+" else 1
        offset = sign * (int(m.group(9)) * 3600 + int(m.group(10)) * 60)
    total_sec = shim._days_from_civil(y, mo, d) * 86400 + h * 3600 + mi * 60 + sec + offset
    return total_sec * 1_000_000_000 + nsec

stamps = ["2026-01-05T09:00:00", "0001-01-01T00:00:00", "9999-12-31T23:59:60", "2026-13-05T09:00:00", "2026-00-05T09:00:00",
    "2026-01-32T09:00:00", "2026-01-05T24:00:00", "2026-01-05T09:60:00", "2026-01-05T09:00:61", "2026-01-05t09:00:00",
    "2026-01-05 09:00:00", "2026-1-05T09:00:00", "2026-01-05T9:00:00", "2026/01/05T09:00:00", "2026-01-05T09-00-00",
    "+026-01-05T09:00:00", "2026-01-05T09:00:0 ", "２０２６-01-05T09:00:00", "2026-01-05T09:00:0٠", "2026-01-05T09:00:00²"]
fractions = ["", ".", ".0", ".5", ".000", ".123", ".123456", ".123456789", ".1234567891234", ".٠٠٠", ".12a", ". 1", ".-1", ".²", "0", ","]
zones = ["Z", "z", "", "+00:00", "-00:00", "+05:30", "-08:00", "+0530", "Z\n", "Z ", "ZZ", "Ｚ", "+05:30\n", "\n"]
cases = ["", " ", "Z", "2026", "2026-01-05", "T", " 2026-01-05T09:00:00Z", "\n2026-01-05T09:00:00Z"]
cases += [a + b + c for a in stamps for b in fractions for c in zones]
bad = [c for c in cases if shim._parse_rfc3339_ns(c) != reference(c)]
parsed = sum(1 for c in cases if reference(c) is not None)
print(json.dumps({"value": [bad, len(cases), parsed, shim._parse_rfc3339_ns("2026-01-05T09:00:00.250Z")]}))
`
	got := pythonJSONValue(t, pythonEnv(t), script).([]any)
	if bad := got[0].([]any); len(bad) != 0 {
		t.Fatalf("clock parser disagrees with the pattern for %q", bad)
	}
	if got[1].(float64) < 4000 || got[2].(float64) < 300 || got[3].(float64) != 1767603600250000000 {
		t.Fatalf("unexpected parser coverage: %v", got[1:])
	}
}
