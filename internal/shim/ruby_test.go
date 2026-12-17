package shim

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/clock"
)

func findRuby(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("ruby")
	if err == nil {
		return path
	}
	if os.Getenv("CI") != "" {
		t.Fatal("ruby is not installed on CI")
	}
	t.Skip("ruby is not installed")
	return ""
}

func runRuby(t *testing.T, rubyBin, dir, script string, extraEnv ...string) string {
	t.Helper()
	cmd := rubyCommand(t, rubyBin, script, extraEnv...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ruby failed: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func rubyCommand(t *testing.T, rubyBin, script string, extraEnv ...string) *exec.Cmd {
	t.Helper()
	rbLib, err := RubyLib(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(rubyBin, "-e", script)
	var env []string
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok {
			if strings.EqualFold(k, "RUBYLIB") || strings.EqualFold(k, "RUBYOPT") ||
				strings.HasPrefix(strings.ToUpper(k), "DOPPEL_") {
				continue
			}
		}
		env = append(env, kv)
	}
	if cur := os.Getenv("RUBYLIB"); cur != "" {
		rbLib = rbLib + string(os.PathListSeparator) + cur
	}
	env = append(env, "RUBYLIB="+rbLib, "RUBYOPT="+RubyOpt(os.Getenv("RUBYOPT")))
	env = append(env, extraEnv...)
	cmd.Env = env
	return cmd
}

func TestRubyLibAndOpt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dir with spaces")
	lib, err := RubyLib(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(lib, "doppel_shim.rb")); err != nil {
		t.Fatalf("missing doppel_shim.rb: %v", err)
	}
	lib2, err := RubyLib(dir)
	if err != nil || lib2 != lib {
		t.Fatalf("second RubyLib call mismatch: %q vs %q (%v)", lib2, lib, err)
	}
	if got := RubyOpt(""); got != "-rdoppel_shim" {
		t.Fatalf("RubyOpt(\"\") = %q", got)
	}
	if got := RubyOpt("-W0 -rbundler/setup"); got != "-rdoppel_shim -W0 -rbundler/setup" {
		t.Fatalf("RubyOpt(existing) = %q", got)
	}
	if got := RubyOpt("-W0 -rdoppel_shim"); got != "-W0 -rdoppel_shim" {
		t.Fatalf("RubyOpt(idempotent) = %q", got)
	}
}

func TestRubyShimFixesWallClockAndLeavesMonotonicAlone(t *testing.T) {
	rubyBin := findRuby(t)
	script := `
require "json"
require "date"
m1 = Process.clock_gettime(Process::CLOCK_MONOTONIC, :nanosecond)
sleep 0.02
m2 = Process.clock_gettime(Process::CLOCK_MONOTONIC, :nanosecond)
t_now = Time.now
t_new = Time.new
t_explicit = Time.new(2020, 2, 3, 4, 5, 6, "+00:00")
puts JSON.generate({
  now_sec: t_now.to_i,
  now_nsec: t_now.nsec,
  new_sec: t_new.to_i,
  new_nsec: t_new.nsec,
  explicit_sec: t_explicit.to_i,
  rt_ns: Process.clock_gettime(Process::CLOCK_REALTIME, :nanosecond),
  rt_ms: Process.clock_gettime(Process::CLOCK_REALTIME, :millisecond),
  rt_sec: Process.clock_gettime(Process::CLOCK_REALTIME, :second),
  date_today: Date.today.iso8601,
  dt_epoch: DateTime.now.to_time.to_i,
  dt_nsec: DateTime.now.to_time.nsec,
  mono_moved: m2 > m1
})
`
	for _, tc := range []struct {
		clock     string
		sec, nsec int64
	}{
		{"2026-01-05T09:00:00Z", 1767603600, 0},
		{"2026-01-05T10:30:00.25+01:30", 1767603600, 250000000},
		{"1969-12-31T23:59:59-00:00", -1, 0},
	} {
		raw := runRuby(t, rubyBin, "", script, "DOPPEL_CLOCK="+tc.clock, "TZ=UTC")
		var got struct {
			NowSec      int64  `json:"now_sec"`
			NowNsec     int64  `json:"now_nsec"`
			NewSec      int64  `json:"new_sec"`
			NewNsec     int64  `json:"new_nsec"`
			ExplicitSec int64  `json:"explicit_sec"`
			RtNs        int64  `json:"rt_ns"`
			RtMs        int64  `json:"rt_ms"`
			RtSec       int64  `json:"rt_sec"`
			DateToday   string `json:"date_today"`
			DtEpoch     int64  `json:"dt_epoch"`
			DtNsec      int64  `json:"dt_nsec"`
			MonoMoved   bool   `json:"mono_moved"`
		}
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatalf("parse %q: %v", raw, err)
		}
		wantNs := tc.sec*1_000_000_000 + tc.nsec
		if got.NowSec != tc.sec || got.NowNsec != tc.nsec || got.NewSec != tc.sec || got.NewNsec != tc.nsec {
			t.Fatalf("DOPPEL_CLOCK=%s: Time mismatch %+v", tc.clock, got)
		}
		if got.ExplicitSec != time.Date(2020, 2, 3, 4, 5, 6, 0, time.UTC).Unix() {
			t.Fatalf("Time.new with explicit args altered: %+v", got)
		}
		if got.RtNs != wantNs || got.RtSec != tc.sec || got.DtEpoch != tc.sec || got.DtNsec != tc.nsec {
			t.Fatalf("DOPPEL_CLOCK=%s: clock_gettime/DateTime mismatch %+v (want ns=%d)", tc.clock, got, wantNs)
		}
		if !got.MonoMoved {
			t.Fatalf("monotonic clock did not advance: %+v", got)
		}
	}

	rawReal := runRuby(t, rubyBin, "", script, "TZ=UTC")
	var realGot struct {
		NowSec int64 `json:"now_sec"`
	}
	if err := json.Unmarshal([]byte(rawReal), &realGot); err != nil {
		t.Fatalf("parse %q: %v", rawReal, err)
	}
	if now := time.Now().Unix(); realGot.NowSec < now-60 || realGot.NowSec > now+60 {
		t.Fatalf("without DOPPEL_CLOCK want real time, got %d (now=%d)", realGot.NowSec, now)
	}
}

func TestRubyShimFollowsClockFile(t *testing.T) {
	rubyBin := findRuby(t)
	dir := t.TempDir()
	rbLib, err := RubyLib(dir)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	clk, err := clock.Stepped(base, 1500*time.Millisecond, filepath.Join(dir, clock.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer clk.Close()

	script := `
$stdout.sync = true
show = -> { t = Time.now; puts "#{t.to_i} #{t.nsec} #{Process.clock_gettime(Process::CLOCK_REALTIME, :nanosecond)}" }
show.call
$stdin.each_line { show.call }
`
	cmd := exec.Command(rubyBin, "-e", script)
	cmd.Env = append(os.Environ(), "RUBYLIB="+rbLib, "RUBYOPT="+RubyOpt(""))
	for k, v := range clk.Env() {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	lines := bufio.NewScanner(out)
	expect := func(step int64) {
		t.Helper()
		if !lines.Scan() {
			t.Fatalf("no output: %v", lines.Err())
		}
		at := base.Add(time.Duration(step) * 1500 * time.Millisecond)
		want := fmt.Sprintf("%d %d %d", at.Unix(), at.Nanosecond(), at.UnixNano())
		if got := lines.Text(); got != want {
			t.Fatalf("step %d: got %q, want %q", step, got, want)
		}
	}
	expect(0)
	for _, step := range []int64{1, 3} {
		clk.At(step)
		io.WriteString(in, "go\n")
		expect(step)
	}
	in.Close()
}

func TestRubyShimSeedsRandomAndSecureRandom(t *testing.T) {
	rubyBin := findRuby(t)
	script := `
require "json"
require "securerandom"
require "openssl"
explicit_rng = Random.new(12345)
explicit_val = explicit_rng.rand(1_000_000)
unseeded_rng = Random.new
arr = [1, 2, 3, 4, 5, 6, 7, 8]
puts JSON.generate({
  k_rand: rand,
  k_rand_int: rand(1000),
  k_rand_neg: rand(-500),
  k_rand_range: rand(10..99),
  r_rand: Random.rand(1000),
  r_bytes: Random.bytes(8).unpack1("H*"),
  r_urandom: Random.urandom(16).unpack1("H*"),
  r_new_seed: Random.new_seed.to_s,
  r_unseeded: unseeded_rng.rand(1_000_000),
  r_explicit: explicit_val,
  sample: arr.sample(3),
  shuffle: arr.shuffle,
  sr_hex: SecureRandom.hex(16),
  sr_uuid: SecureRandom.uuid,
  sr_b64: SecureRandom.urlsafe_base64(16),
  sr_bytes: SecureRandom.random_bytes(16).unpack1("H*"),
  sr_num: SecureRandom.random_number(1_000_000),
  ossl: OpenSSL::Random.random_bytes(16).unpack1("H*"),
  obj_pub_rand: Object.new.respond_to?(:rand),
  kernel_pub_rand: Kernel.respond_to?(:rand)
})
`
	a := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/app")
	b := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/app")
	if a != b {
		t.Fatalf("same seed diverged:\n%s\n%s", a, b)
	}
	c := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/other")
	if a == c {
		t.Fatalf("different seeds produced identical output:\n%s", a)
	}
	var parsedA, parsedC map[string]any
	if err := json.Unmarshal([]byte(a), &parsedA); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(c), &parsedC); err != nil {
		t.Fatal(err)
	}
	if parsedA["r_explicit"] != parsedC["r_explicit"] {
		t.Fatalf("explicit Random.new(12345) should stay identical across seeds: %v vs %v", parsedA["r_explicit"], parsedC["r_explicit"])
	}
	if parsedA["obj_pub_rand"] != false || parsedA["kernel_pub_rand"] != true {
		t.Fatalf("Kernel#rand visibility changed: obj=%v kernel=%v", parsedA["obj_pub_rand"], parsedA["kernel_pub_rand"])
	}
	if parsedA["sr_hex"] == parsedC["sr_hex"] || parsedA["sr_uuid"] == parsedC["sr_uuid"] || parsedA["ossl"] == parsedC["ossl"] {
		t.Fatalf("different seeds collided on SecureRandom/OpenSSL: a=%v c=%v", parsedA, parsedC)
	}
	d := runRuby(t, rubyBin, "", script)
	e := runRuby(t, rubyBin, "", script)
	if d == e {
		t.Fatalf("without DOPPEL_SEED output should vary:\n%s", d)
	}
}

func TestRubyShimExplicitSrandAndReseed(t *testing.T) {
	rubyBin := findRuby(t)
	script := `
require "json"
srand(777)
e1 = [rand(10000), Random.rand(10000), [1,2,3,4,5].shuffle]
srand(777)
e2 = [rand(10000), Random.rand(10000), [1,2,3,4,5].shuffle]
srand
d1 = rand(100000)
puts JSON.generate({ e1: e1, e2: e2, d1: d1 })
`
	a := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/app")
	b := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/app")
	if a != b {
		t.Fatalf("explicit srand + reseed should repeat:\n%s\n%s", a, b)
	}
	var got struct {
		E1 []any `json:"e1"`
		E2 []any `json:"e2"`
		D1 int   `json:"d1"`
	}
	if err := json.Unmarshal([]byte(a), &got); err != nil {
		t.Fatal(err)
	}
	b1, _ := json.Marshal(got.E1)
	b2, _ := json.Marshal(got.E2)
	if string(b1) != string(b2) {
		t.Fatalf("srand(777) did not repeat: %s vs %s", b1, b2)
	}
}

func TestRubyShimPerFileStreamsAndSubprocess(t *testing.T) {
	rubyBin := findRuby(t)
	dir := t.TempDir()
	fileA := filepath.Join(dir, "a.rb")
	fileB := filepath.Join(dir, "b.rb")
	child := filepath.Join(dir, "child.rb")
	mainFile := filepath.Join(dir, "main.rb")

	if err := os.WriteFile(fileA, []byte("require 'securerandom'\ndef draw_a(extra); SecureRandom.hex(8) if extra; SecureRandom.hex(8); end\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("require 'securerandom'\ndef draw_b; SecureRandom.hex(8); end\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(child, []byte("require 'securerandom'\nputs SecureRandom.hex(8)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainSrc := `
require "json"
require_relative "a"
require_relative "b"
extra = ENV["EXTRA"] == "1"
a = draw_a(extra)
b = draw_b
c1 = IO.popen([RbConfig.ruby, "child.rb"], &:read).strip
c2 = IO.popen([RbConfig.ruby, "child.rb"], &:read).strip
puts JSON.generate({ a: a, b: b, c1: c1, c2: c2 })
`
	if err := os.WriteFile(mainFile, []byte(mainSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	runMain := func(extra string) map[string]string {
		t.Helper()
		rbLib, err := RubyLib(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(rubyBin, mainFile)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "RUBYLIB="+rbLib, "RUBYOPT="+RubyOpt(""), "DOPPEL_SEED=s/app", "DOPPEL_STREAMS=file", "EXTRA="+extra)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		var m map[string]string
		if err := json.Unmarshal(out, &m); err != nil {
			t.Fatalf("parse %q: %v", out, err)
		}
		return m
	}

	r1 := runMain("0")
	r2 := runMain("0")
	if fmt.Sprint(r1) != fmt.Sprint(r2) {
		t.Fatalf("repeat run diverged: %v vs %v", r1, r2)
	}
	if r1["c1"] == r1["c2"] {
		t.Fatalf("two spawned child processes collided: %v", r1)
	}
	rExtra := runMain("1")
	if rExtra["a"] == r1["a"] {
		t.Fatalf("extra draw in a.rb should shift a.rb: %v vs %v", r1, rExtra)
	}
	if rExtra["b"] != r1["b"] {
		t.Fatalf("extra draw in a.rb should not shift b.rb under file streams: %v vs %v", r1, rExtra)
	}
}

func TestRubyShimForkDerivesChildStream(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fork is not supported on Windows")
	}
	rubyBin := findRuby(t)
	script := `
require "securerandom"
r, w = IO.pipe
pid = fork do
  r.close
  w.puts "#{ENV['DOPPEL_SEED']} #{SecureRandom.hex(8)}"
  w.close
end
w.close
child_out = r.read.strip
r.close
Process.wait(pid)
puts "#{SecureRandom.hex(8)} #{child_out}"
`
	a := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/app")
	b := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/app")
	if a != b {
		t.Fatalf("forked runs diverged:\n%s\n%s", a, b)
	}
	fields := strings.Fields(a)
	if len(fields) != 3 || fields[1] != "s/app/fork.1" || fields[0] == fields[2] {
		t.Fatalf("unexpected fork output: %q", a)
	}
}

func TestRubyShimRandomSeedAndRandomNumber(t *testing.T) {
	rubyBin := findRuby(t)
	script := `
require "json"
seed_fn = Random.respond_to?(:seed) ? -> { Random.seed } : -> { Random::DEFAULT.seed }
has_rn_init = Random.respond_to?(:random_number)
init_seed = seed_fn.call
from_init_seed = Random.new(init_seed).rand(1_000_000)
init_rn = has_rn_init ? [Random.random_number, Random.random_number(0), Random.random_number(nil), Random.random_number(1_000_000), Random.random_number(10..99)] : []

srand(1234)
after_srand_seed_1 = seed_fn.call
from_srand_seed_1 = Random.new(after_srand_seed_1).rand(1_000_000)
srand_rn_1 = has_rn_init ? [Random.random_number, Random.random_number(1_000_000), Random.random_number(10..99)] : []

srand(1234)
after_srand_seed_2 = seed_fn.call
from_srand_seed_2 = Random.new(after_srand_seed_2).rand(1_000_000)
srand_rn_2 = has_rn_init ? [Random.random_number, Random.random_number(1_000_000), Random.random_number(10..99)] : []

require "securerandom"
has_rn_post = Random.respond_to?(:random_number)
srand
reseeded_seed = seed_fn.call
from_reseeded = Random.new(reseeded_seed).rand(1_000_000)
reseeded_rn = has_rn_post ? Random.random_number(1_000_000) : Random.rand(1_000_000)

puts JSON.generate({
  has_rn_init: has_rn_init,
  init_seed: init_seed.to_s,
  from_init_seed: from_init_seed,
  init_rn: init_rn,
  after_srand_seed_1: after_srand_seed_1.to_s,
  after_srand_seed_2: after_srand_seed_2.to_s,
  from_srand_seed_1: from_srand_seed_1,
  from_srand_seed_2: from_srand_seed_2,
  srand_rn_1: srand_rn_1,
  srand_rn_2: srand_rn_2,
  reseeded_seed: reseeded_seed.to_s,
  from_reseeded: from_reseeded,
  reseeded_rn: reseeded_rn
})
`
	a := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/app")
	b := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/app")
	if a != b {
		t.Fatalf("same seed diverged on Random.seed/Random.random_number:\n%s\n%s", a, b)
	}
	c := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/other")
	if a == c {
		t.Fatalf("different seeds produced identical Random.seed/Random.random_number output:\n%s", a)
	}
	var parsedA, parsedC struct {
		HasRNInit       bool   `json:"has_rn_init"`
		InitSeed        string `json:"init_seed"`
		FromInitSeed    int    `json:"from_init_seed"`
		InitRN          []any  `json:"init_rn"`
		AfterSrandSeed1 string `json:"after_srand_seed_1"`
		AfterSrandSeed2 string `json:"after_srand_seed_2"`
		FromSrandSeed1  int    `json:"from_srand_seed_1"`
		FromSrandSeed2  int    `json:"from_srand_seed_2"`
		SrandRN1        []any  `json:"srand_rn_1"`
		SrandRN2        []any  `json:"srand_rn_2"`
		ReseededSeed    string `json:"reseeded_seed"`
		FromReseeded    int    `json:"from_reseeded"`
		ReseededRN      int    `json:"reseeded_rn"`
	}
	if err := json.Unmarshal([]byte(a), &parsedA); err != nil {
		t.Fatalf("parse a: %v", err)
	}
	if err := json.Unmarshal([]byte(c), &parsedC); err != nil {
		t.Fatalf("parse c: %v", err)
	}
	if parsedA.InitSeed == parsedC.InitSeed {
		t.Fatalf("different DOPPEL_SEED values collided on Random.seed: %s", parsedA.InitSeed)
	}
	if parsedA.AfterSrandSeed1 != "1234" || parsedA.AfterSrandSeed2 != "1234" {
		t.Fatalf("Random.seed after srand(1234) = %q, %q; want 1234", parsedA.AfterSrandSeed1, parsedA.AfterSrandSeed2)
	}
	if parsedA.FromSrandSeed1 != parsedA.FromSrandSeed2 {
		t.Fatalf("Random.new(Random.seed) after srand(1234) did not repeat: %d vs %d", parsedA.FromSrandSeed1, parsedA.FromSrandSeed2)
	}
	rn1JSON, _ := json.Marshal(parsedA.SrandRN1)
	rn2JSON, _ := json.Marshal(parsedA.SrandRN2)
	if string(rn1JSON) != string(rn2JSON) {
		t.Fatalf("Random.random_number after srand(1234) did not repeat: %s vs %s", rn1JSON, rn2JSON)
	}
	if parsedA.HasRNInit {
		initRNA, _ := json.Marshal(parsedA.InitRN)
		initRNC, _ := json.Marshal(parsedC.InitRN)
		if string(initRNA) == string(initRNC) {
			t.Fatalf("different seeds collided on Random.random_number: %s", initRNA)
		}
	}
	d := runRuby(t, rubyBin, "", script)
	e := runRuby(t, rubyBin, "", script)
	if d == e {
		t.Fatalf("without DOPPEL_SEED Random.seed/Random.random_number should vary:\n%s", d)
	}
}

func TestRubyShimClockWorksInTrapContext(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX signal trap test requires Unix")
	}
	rubyBin := findRuby(t)

	staticScript := `
require "json"
require "date"
caught = nil
err = nil
trap("INT") do
  begin
    t_now = Time.now
    t_new = Time.new
    caught = {
      now_sec: t_now.to_i,
      now_nsec: t_now.nsec,
      new_sec: t_new.to_i,
      rt_ns: Process.clock_gettime(Process::CLOCK_REALTIME, :nanosecond),
      date_today: Date.today.iso8601,
      dt_epoch: DateTime.now.to_time.to_i
    }
  rescue Exception => e
    err = "#{e.class}: #{e.message}"
  end
end
Process.kill("INT", Process.pid)
100.times do
  break if caught || err
  sleep 0.005
end
raise err if err
raise "signal trap did not run" unless caught
puts JSON.generate(caught)
`
	raw := runRuby(t, rubyBin, "", staticScript, "DOPPEL_CLOCK=2026-01-05T09:00:00Z", "TZ=UTC")
	var got struct {
		NowSec    int64  `json:"now_sec"`
		NowNsec   int64  `json:"now_nsec"`
		NewSec    int64  `json:"new_sec"`
		RtNs      int64  `json:"rt_ns"`
		DateToday string `json:"date_today"`
		DtEpoch   int64  `json:"dt_epoch"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	const wantSec int64 = 1767603600
	if got.NowSec != wantSec || got.NowNsec != 0 || got.NewSec != wantSec ||
		got.RtNs != wantSec*1_000_000_000 || got.DateToday != "2026-01-05" || got.DtEpoch != wantSec {
		t.Fatalf("trap static clock mismatch: %+v", got)
	}

	dir := t.TempDir()
	rbLib, err := RubyLib(dir)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	clk, err := clock.Stepped(base, 1500*time.Millisecond, filepath.Join(dir, clock.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer clk.Close()

	fileScript := `
$stdout.sync = true
caught = nil
err = nil
trap("INT") do
  begin
    t = Time.now
    rt = Process.clock_gettime(Process::CLOCK_REALTIME, :nanosecond)
    caught = "#{t.to_i} #{t.nsec} #{rt}"
  rescue Exception => e
    err = "#{e.class}: #{e.message}"
  end
end
puts "ready"
$stdin.gets
Process.kill("INT", Process.pid)
100.times do
  break if caught || err
  sleep 0.005
end
if err
  puts "ERR #{err}"
  exit 1
end
puts caught
`
	cmd := exec.Command(rubyBin, "-e", fileScript)
	cmd.Env = append(os.Environ(), "RUBYLIB="+rbLib, "RUBYOPT="+RubyOpt(""))
	for k, v := range clk.Env() {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()

	lines := bufio.NewScanner(out)
	if !lines.Scan() || lines.Text() != "ready" {
		t.Fatalf("expected ready, got %q (err=%v)", lines.Text(), lines.Err())
	}
	clk.At(2)
	io.WriteString(in, "go\n")
	in.Close()
	if !lines.Scan() {
		t.Fatalf("no output after stepped trap: %v", lines.Err())
	}
	at := base.Add(2 * 1500 * time.Millisecond)
	want := fmt.Sprintf("%d %d %d", at.Unix(), at.Nanosecond(), at.UnixNano())
	if gotLine := lines.Text(); gotLine != want {
		t.Fatalf("stepped clock file in trap: got %q, want %q", gotLine, want)
	}
}

func TestRubyShimIOPopenDashDerivesChildStream(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("IO.popen(\"-\") requires fork")
	}
	rubyBin := findRuby(t)
	script := `
require "json"
require "securerandom"

block_child = IO.popen("-") do |io|
  if io
    io.read.strip
  else
    puts "#{ENV['DOPPEL_SEED']} #{SecureRandom.hex(8)} #{rand(1_000_000)}"
    $stdout.flush
    exit!(0)
  end
end

io = IO.popen("-", "r+")
if io
  nonblock_child = io.read.strip
  io.close
else
  puts "#{ENV['DOPPEL_SEED']} #{SecureRandom.hex(8)} #{rand(1_000_000)}"
  $stdout.flush
  exit!(0)
end

env_child = IO.popen({ "DOPPEL_TEST_MARKER" => "ok" }, "-") do |io2|
  if io2
    io2.read.strip
  else
    puts "#{ENV['DOPPEL_SEED']} #{SecureRandom.hex(8)} #{rand(1_000_000)}"
    $stdout.flush
    exit!(0)
  end
end

puts JSON.generate({
  parent_hex: SecureRandom.hex(8),
  parent_rand: rand(1_000_000),
  block_child: block_child,
  nonblock_child: nonblock_child,
  env_child: env_child
})
`
	a := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/app")
	b := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/app")
	if a != b {
		t.Fatalf("IO.popen(\"-\") runs diverged:\n%s\n%s", a, b)
	}
	c := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/other")
	if a == c {
		t.Fatalf("different seeds collided on IO.popen(\"-\"):\n%s", a)
	}
	var got struct {
		ParentHex     string `json:"parent_hex"`
		ParentRand    int    `json:"parent_rand"`
		BlockChild    string `json:"block_child"`
		NonBlockChild string `json:"nonblock_child"`
		EnvChild      string `json:"env_child"`
	}
	if err := json.Unmarshal([]byte(a), &got); err != nil {
		t.Fatalf("parse %q: %v", a, err)
	}
	bf := strings.Fields(got.BlockChild)
	nf := strings.Fields(got.NonBlockChild)
	ef := strings.Fields(got.EnvChild)
	if len(bf) != 3 || bf[0] != "s/app/fork.1" {
		t.Fatalf("unexpected block IO.popen(\"-\") output: %q", got.BlockChild)
	}
	if len(nf) != 3 || nf[0] != "s/app/fork.2" {
		t.Fatalf("unexpected non-block IO.popen(\"-\") output: %q", got.NonBlockChild)
	}
	if len(ef) != 3 || ef[0] != "s/app/fork.3" {
		t.Fatalf("unexpected env IO.popen(\"-\") output: %q", got.EnvChild)
	}
	hexes := map[string]bool{got.ParentHex: true, bf[1]: true, nf[1]: true, ef[1]: true}
	if len(hexes) != 4 {
		t.Fatalf("parent and IO.popen(\"-\") children shared SecureRandom stream: %+v", got)
	}
}

func TestRubyShimReentrantArgCallbacksDoNotDeadlock(t *testing.T) {
	rubyBin := findRuby(t)
	script := `
require "json"

make_reentrant = ->(offset) do
  obj = Object.new
  obj.define_singleton_method(:to_int) { rand(10) + offset }
  obj
end

stream_k_rand = rand(make_reentrant.call(1))
stream_r_rand = Random.rand(make_reentrant.call(1))
stream_r_num = Random.respond_to?(:random_number) ? Random.random_number(make_reentrant.call(1)) : nil
stream_r_bytes = Random.bytes(make_reentrant.call(1)).unpack1("H*")
stream_sample = (1..20).to_a.sample(make_reentrant.call(1))

srand(1234)
x = Object.new
def x.to_int
  rand(10) + 1
end
explicit_k_rand = rand(x)
explicit_r_rand = Random.rand(x)
explicit_r_num = Random.respond_to?(:random_number) ? Random.random_number(x) : nil
explicit_r_bytes = Random.bytes(x).unpack1("H*")
explicit_sample = (1..20).to_a.sample(x)

reseed_arg = Object.new
def reseed_arg.to_int
  srand(999)
  1000
end
after_inner_srand = rand(reseed_arg)
expected_after_999 = Random.new(999).rand(1000)

srand(make_reentrant.call(100))
after_srand_obj = rand(1000)

puts JSON.generate({
  stream_k_rand: stream_k_rand,
  stream_r_rand: stream_r_rand,
  stream_r_num: stream_r_num,
  stream_r_bytes: stream_r_bytes,
  stream_sample: stream_sample,
  explicit_k_rand: explicit_k_rand,
  explicit_r_rand: explicit_r_rand,
  explicit_r_num: explicit_r_num,
  explicit_r_bytes: explicit_r_bytes,
  explicit_sample: explicit_sample,
  after_inner_srand: after_inner_srand,
  expected_after_999: expected_after_999,
  after_srand_obj: after_srand_obj
})
`
	a := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/app")
	b := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/app")
	if a != b {
		t.Fatalf("reentrant callback runs diverged:\n%s\n%s", a, b)
	}
	var got struct {
		AfterInnerSrand  int `json:"after_inner_srand"`
		ExpectedAfter999 int `json:"expected_after_999"`
	}
	if err := json.Unmarshal([]byte(a), &got); err != nil {
		t.Fatalf("parse %q: %v", a, err)
	}
	if got.AfterInnerSrand != got.ExpectedAfter999 {
		t.Fatalf("inner srand in to_int did not take effect before outer rand: got %d, want %d", got.AfterInnerSrand, got.ExpectedAfter999)
	}
}

func TestRubyShimExplicitDefaultRngArgInArrayMethods(t *testing.T) {
	rubyBin := findRuby(t)
	script := `
require "json"
arr = (1..20).to_a
has_default_inst = !Random.respond_to?(:seed) && defined?(Random::DEFAULT) && Random::DEFAULT.is_a?(Random)
shuf_bang = arr.dup
shuf_bang.shuffle!(random: Random)
nil_sample_err = begin
  arr.sample(8, random: nil)
  "none"
rescue NoMethodError => e
  e.class.name
end
nil_shuffle_err = begin
  arr.shuffle(random: nil)
  "none"
rescue NoMethodError => e
  e.class.name
end
out = {
  sample_r: arr.sample(8, random: Random),
  sample_one_r: arr.sample(random: Random),
  shuffle_r: arr.shuffle(random: Random),
  shuffle_bang_r: shuf_bang,
  nil_sample_err: nil_sample_err,
  nil_shuffle_err: nil_shuffle_err,
  explicit_sample: arr.sample(8, random: Random.new(12345)),
  explicit_shuffle: arr.shuffle(random: Random.new(12345))
}
if has_default_inst
  shuf_def = arr.dup
  shuf_def.shuffle!(random: Random::DEFAULT)
  out[:sample_default] = arr.sample(8, random: Random::DEFAULT)
  out[:shuffle_default] = arr.shuffle(random: Random::DEFAULT)
  out[:shuffle_bang_default] = shuf_def
end
puts JSON.generate(out)
`
	a := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/app")
	b := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/app")
	if a != b {
		t.Fatalf("same seed diverged for explicit random: Random/DEFAULT:\n%s\n%s", a, b)
	}
	c := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/other")
	if a == c {
		t.Fatalf("different seeds collided for explicit random: Random/DEFAULT:\n%s", a)
	}
	var parsedA, parsedC map[string]any
	if err := json.Unmarshal([]byte(a), &parsedA); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(c), &parsedC); err != nil {
		t.Fatal(err)
	}
	if parsedA["nil_sample_err"] != "NoMethodError" || parsedA["nil_shuffle_err"] != "NoMethodError" {
		t.Fatalf("expected random: nil to preserve native NoMethodError: %v", parsedA)
	}
	if fmt.Sprint(parsedA["explicit_sample"]) != fmt.Sprint(parsedC["explicit_sample"]) ||
		fmt.Sprint(parsedA["explicit_shuffle"]) != fmt.Sprint(parsedC["explicit_shuffle"]) {
		t.Fatalf("explicit Random.new(12345) should stay identical across seeds: a=%v c=%v", parsedA, parsedC)
	}
	for _, key := range []string{"sample_r", "shuffle_r", "shuffle_bang_r"} {
		if fmt.Sprint(parsedA[key]) == fmt.Sprint(parsedC[key]) {
			t.Fatalf("different seeds collided on %s: a=%v c=%v", key, parsedA[key], parsedC[key])
		}
	}
	d := runRuby(t, rubyBin, "", script)
	e := runRuby(t, rubyBin, "", script)
	if d == e {
		t.Fatalf("without DOPPEL_SEED output should vary:\n%s", d)
	}
}

func TestRubyShimRandomWorksInTrapContext(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX signal trap test requires Unix")
	}
	rubyBin := findRuby(t)
	script := `
require "json"
require "securerandom"
seed_fn = Random.respond_to?(:seed) ? -> { Random.seed } : -> { Random::DEFAULT.seed }
caught = nil
err = nil
trap("INT") do
  begin
    first = {
      k_rand: rand,
      k_rand_int: rand(1_000_000),
      r_rand: Random.rand(1_000_000),
      r_seed: seed_fn.call.to_s,
      r_num: Random.respond_to?(:random_number) ? Random.random_number(1_000_000) : nil,
      sample: (1..20).to_a.sample(5),
      sr_hex: SecureRandom.hex(8)
    }
    srand(1234)
    after_srand = [rand(1_000_000), Random.rand(1_000_000), seed_fn.call.to_s]
    caught = { first: first, after_srand: after_srand }
  rescue Exception => e
    err = "#{e.class}: #{e.message}"
  end
end
Process.kill("INT", Process.pid)
100.times do
  break if caught || err
  sleep 0.005
end
raise err if err
raise "signal trap did not run" unless caught
puts JSON.generate(caught)
`
	a := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/app")
	b := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/app")
	if a != b {
		t.Fatalf("same seed diverged in signal trap:\n%s\n%s", a, b)
	}
	c := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/other")
	if a == c {
		t.Fatalf("different seeds collided in signal trap:\n%s", a)
	}
}

func TestRubyShimRandomSubclassConstructors(t *testing.T) {
	rubyBin := findRuby(t)
	script := `
require "json"

class FixedSeedRandom < Random
  def initialize
    super(123)
  end
end

class DefaultSeedRandom < Random
  def initialize
    super()
  end
end

class ImplicitSubRandom < Random
end

class KwargRandom < Random
  attr_reader :label

  def initialize(label:, seed: nil)
    @label = label
    seed ? super(seed) : super()
  end
end

fixed = FixedSeedRandom.new
default_sub = DefaultSeedRandom.new
implicit_sub = ImplicitSubRandom.new
kw_default = KwargRandom.new(label: "a")
kw_explicit = KwargRandom.new(label: "b", seed: 456)

puts JSON.generate({
  fixed_val: fixed.rand(1_000_000),
  expected_123: Random.new(123).rand(1_000_000),
  default_sub_val: default_sub.rand(1_000_000),
  implicit_sub_val: implicit_sub.rand(1_000_000),
  kw_default_label: kw_default.label,
  kw_default_val: kw_default.rand(1_000_000),
  kw_explicit_label: kw_explicit.label,
  kw_explicit_val: kw_explicit.rand(1_000_000),
  expected_456: Random.new(456).rand(1_000_000)
})
`
	a := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/app")
	b := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/app")
	if a != b {
		t.Fatalf("same seed diverged for Random subclasses:\n%s\n%s", a, b)
	}
	c := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/other")
	if a == c {
		t.Fatalf("different seeds collided for unseeded Random subclasses:\n%s", a)
	}
	var got struct {
		FixedVal        int    `json:"fixed_val"`
		Expected123     int    `json:"expected_123"`
		KwDefaultLabel  string `json:"kw_default_label"`
		KwExplicitLabel string `json:"kw_explicit_label"`
		KwExplicitVal   int    `json:"kw_explicit_val"`
		Expected456     int    `json:"expected_456"`
	}
	if err := json.Unmarshal([]byte(a), &got); err != nil {
		t.Fatalf("parse %q: %v", a, err)
	}
	if got.FixedVal != got.Expected123 {
		t.Fatalf("FixedSeedRandom mismatch: got %d, want %d", got.FixedVal, got.Expected123)
	}
	if got.KwDefaultLabel != "a" || got.KwExplicitLabel != "b" || got.KwExplicitVal != got.Expected456 {
		t.Fatalf("KwargRandom mismatch: %+v", got)
	}
}

func TestRubyShimIOPopenToStrConvertedOnce(t *testing.T) {
	rubyBin := findRuby(t)
	script := `
require "json"
require "rbconfig"

def make_once_str(value)
  calls = 0
  obj = Object.new
  obj.define_singleton_method(:to_str) do
    calls += 1
    raise "to_str called #{calls} times" if calls > 1
    value
  end
  [obj, -> { calls }]
end

cmd_str = "\"#{RbConfig.ruby}\" -e \"puts ENV['DOPPEL_SEED']\""
cmd_obj, cmd_calls = make_once_str(cmd_str)
cmd_out = IO.popen(cmd_obj, &:read).strip

dash_out = nil
dash_calls_count = nil
if Process.respond_to?(:fork) && RUBY_PLATFORM !~ /mswin|mingw|cygwin/
  dash_obj, dash_calls = make_once_str("-")
  dash_out = IO.popen(dash_obj) do |io|
    if io
      io.read.strip
    else
      puts ENV["DOPPEL_SEED"]
      $stdout.flush
      exit!(0)
    end
  end
  dash_calls_count = dash_calls.call
end

puts JSON.generate({
  cmd_out: cmd_out,
  cmd_calls: cmd_calls.call,
  dash_out: dash_out,
  dash_calls: dash_calls_count
})
`
	raw := runRuby(t, rubyBin, "", script, "DOPPEL_SEED=s/app")
	var got struct {
		CmdOut    string `json:"cmd_out"`
		CmdCalls  int    `json:"cmd_calls"`
		DashOut   string `json:"dash_out"`
		DashCalls *int   `json:"dash_calls"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	if got.CmdCalls != 1 || !strings.HasPrefix(got.CmdOut, "s/app/") {
		t.Fatalf("unexpected cmd to_str result: %+v", got)
	}
	if runtime.GOOS != "windows" {
		if got.DashCalls == nil || *got.DashCalls != 1 || got.DashOut != "s/app/fork.1" {
			t.Fatalf("unexpected dash to_str result: %+v", got)
		}
	}
}

func TestRubyShimAliasedKernelRequire(t *testing.T) {
	const script = `
class << Kernel
  alias_method :loader_require, :require
  def require(path)
    loader_require(path)
  end
end
Kernel.require("date")
raise "loaded twice" if Kernel.require("date")
puts Date.today.iso8601
`
	got := runRuby(t, findRuby(t), "", script, "DOPPEL_CLOCK=2026-01-05T09:00:00Z", "TZ=UTC")
	if got != "2026-01-05" {
		t.Fatalf("Date.today = %q after aliased require", got)
	}
}

func TestRubyShimPrivateKernelHooksAndSystemRuby(t *testing.T) {
	rubyBins := []string{findRuby(t)}
	if runtime.GOOS == "darwin" {
		if _, err := os.Stat("/usr/bin/ruby"); err == nil && rubyBins[0] != "/usr/bin/ruby" {
			rubyBins = append(rubyBins, "/usr/bin/ruby")
		}
	}
	script := `
require "json"
require "date"
require "securerandom"
puts JSON.generate({
  rand_owner_is_kernel: method(:rand).owner == Kernel,
  require_owner_is_kernel: method(:require).owner == Kernel,
  date_today: Date.today.iso8601,
  k_rand: rand(1_000_000),
  sr_hex: SecureRandom.hex(8)
})
`
	for _, bin := range rubyBins {
		a := runRuby(t, bin, "", script, "DOPPEL_CLOCK=2026-01-05T09:00:00Z", "DOPPEL_SEED=s/app", "TZ=UTC")
		b := runRuby(t, bin, "", script, "DOPPEL_CLOCK=2026-01-05T09:00:00Z", "DOPPEL_SEED=s/app", "TZ=UTC")
		if a != b {
			t.Fatalf("%s: same seed/clock diverged:\n%s\n%s", bin, a, b)
		}
		var got struct {
			RandOwnerIsKernel    bool   `json:"rand_owner_is_kernel"`
			RequireOwnerIsKernel bool   `json:"require_owner_is_kernel"`
			DateToday            string `json:"date_today"`
		}
		if err := json.Unmarshal([]byte(a), &got); err != nil {
			t.Fatalf("%s: parse %q: %v", bin, a, err)
		}
		if got.RandOwnerIsKernel || got.RequireOwnerIsKernel {
			t.Fatalf("%s: private Kernel hooks bypassed: %+v", bin, got)
		}
		if got.DateToday != "2026-01-05" {
			t.Fatalf("%s: Date.today = %q, want 2026-01-05", bin, got.DateToday)
		}
	}
}

func TestRubyShimRactorSupport(t *testing.T) {
	rubyBin := findRuby(t)
	script := `
require "json"
require "securerandom"
unless defined?(Ractor)
  puts JSON.generate({ supported: false })
  exit 0
end
Warning[:experimental] = false if defined?(Warning) && Warning.respond_to?(:[]=)
take_r = ->(r) { r.respond_to?(:value) ? r.value : r.take }

main_seed_before = Random.seed.to_s
main_rand = rand(1_000_000)

r_anon = Ractor.new do
  first = {
    k_rand: rand(1_000_000),
    r_rand: Random.rand(1_000_000),
    r_num: Random.random_number(1_000_000),
    r_seed: Random.seed.to_s,
    r_new: Random.new.rand(1_000_000),
    sample: (1..20).to_a.sample(5),
    sample_r: (1..20).to_a.sample(5, random: Random),
    sr_hex: SecureRandom.hex(8),
    now_sec: Time.now.to_i,
    rt_ns: Process.clock_gettime(Process::CLOCK_REALTIME, :nanosecond)
  }
  srand(1234)
  s1 = [Random.seed.to_s, rand(1_000_000)]
  srand(1234)
  s2 = [Random.seed.to_s, rand(1_000_000)]
  { first: first, s1: s1, s2: s2 }
end

r_w1 = Ractor.new(name: "w1") { [rand(1_000_000), SecureRandom.hex(8)] }
r_w2 = Ractor.new(name: "w2") { [rand(1_000_000), SecureRandom.hex(8)] }

anon = take_r.call(r_anon)
w1 = take_r.call(r_w1)
w2 = take_r.call(r_w2)
main_seed_after = Random.seed.to_s

puts JSON.generate({
  supported: true,
  main_seed_before: main_seed_before,
  main_seed_after: main_seed_after,
  main_rand: main_rand,
  anon: anon,
  w1: w1,
  w2: w2
})
`
	a := runRuby(t, rubyBin, "", script, "DOPPEL_CLOCK=2026-01-05T09:00:00Z", "DOPPEL_SEED=s/app", "TZ=UTC")
	b := runRuby(t, rubyBin, "", script, "DOPPEL_CLOCK=2026-01-05T09:00:00Z", "DOPPEL_SEED=s/app", "TZ=UTC")
	if a != b {
		t.Fatalf("same seed/clock diverged across Ractor runs:\n%s\n%s", a, b)
	}
	var parsedA struct {
		Supported      bool   `json:"supported"`
		MainSeedBefore string `json:"main_seed_before"`
		MainSeedAfter  string `json:"main_seed_after"`
		MainRand       int    `json:"main_rand"`
		Anon           struct {
			First struct {
				KRand  int    `json:"k_rand"`
				SrHex  string `json:"sr_hex"`
				NowSec int64  `json:"now_sec"`
				RtNs   int64  `json:"rt_ns"`
			} `json:"first"`
			S1 []any `json:"s1"`
			S2 []any `json:"s2"`
		} `json:"anon"`
		W1 []any `json:"w1"`
		W2 []any `json:"w2"`
	}
	if err := json.Unmarshal([]byte(a), &parsedA); err != nil {
		t.Fatalf("parse %q: %v", a, err)
	}
	if !parsedA.Supported {
		t.Skip("Ractor is not supported on this Ruby version")
	}
	if parsedA.MainSeedBefore != parsedA.MainSeedAfter {
		t.Fatalf("srand inside Ractor leaked to main Ractor: %s vs %s", parsedA.MainSeedBefore, parsedA.MainSeedAfter)
	}
	s1JSON, _ := json.Marshal(parsedA.Anon.S1)
	s2JSON, _ := json.Marshal(parsedA.Anon.S2)
	if string(s1JSON) != string(s2JSON) {
		t.Fatalf("srand(1234) inside Ractor did not repeat: %s vs %s", s1JSON, s2JSON)
	}
	const wantSec int64 = 1767603600
	if parsedA.Anon.First.NowSec != wantSec || parsedA.Anon.First.RtNs != wantSec*1_000_000_000 {
		t.Fatalf("fixed clock mismatch inside Ractor: %+v", parsedA.Anon.First)
	}
	if fmt.Sprint(parsedA.W1) == fmt.Sprint(parsedA.W2) {
		t.Fatalf("named Ractors w1 and w2 collided: %v", parsedA.W1)
	}
	c := runRuby(t, rubyBin, "", script, "DOPPEL_CLOCK=2026-01-05T09:00:00Z", "DOPPEL_SEED=s/other", "TZ=UTC")
	if a == c {
		t.Fatalf("different seeds collided in Ractor:\n%s", a)
	}
}
