package shim

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func rubyInLib(t *testing.T, rubyBin, lib, dir, script string, extraEnv ...string) string {
	t.Helper()
	cmd := exec.Command(rubyBin, "-e", script)
	cmd.Dir = dir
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
	cmd.Env = append(env, append([]string{"RUBYLIB=" + lib, "RUBYOPT=" + RubyOpt("")}, extraEnv...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ruby failed: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func rubyCacheFiles(t *testing.T, lib string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(lib, rubyBodyName+".*.iseq"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

const rubyCacheScript = `
require "json"
require "securerandom"
require "time"
File.write("helper.rb", "def helper_draw = rand(1_000_000)\n")
require_relative "helper"
child = IO.popen([RbConfig.ruby, "-e", "print rand(1_000_000)"], &:read)
puts JSON.generate([
  Time.now.utc.iso8601(3), rand(1_000_000), Random.new.rand(1_000_000), SecureRandom.hex(8), helper_draw, child,
  DoppelShim::SHIM_FILE == File.join(ENV["RUBYLIB"], ENV["BODY"]), DoppelShim::LOADER_FILE == File.join(ENV["RUBYLIB"], "doppel_shim.rb"),
])
`

func TestRubyShimCompiledCopyMatchesSource(t *testing.T) {
	rubyBin := findRuby(t)
	env := []string{"DOPPEL_CLOCK=2026-01-05T09:00:00Z", "DOPPEL_SEED=s/app", "DOPPEL_STREAMS=file", "BODY=" + rubyBodyName}
	run := func(lib string, extra ...string) string {
		return rubyInLib(t, rubyBin, lib, t.TempDir(), rubyCacheScript, append(env, extra...)...)
	}
	sourceLib, err := RubyLib(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	want := run(sourceLib, "DOPPEL_INTERNAL_RUBY_SHIM=source")
	if files := rubyCacheFiles(t, sourceLib); len(files) != 0 {
		t.Fatalf("source mode wrote %v", files)
	}
	if !strings.Contains(want, `"2026-01-05T09:00:00.000Z"`) || !strings.HasSuffix(want, "true,true]") {
		t.Fatalf("unexpected shim output: %s", want)
	}
	lib, err := RubyLib(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := run(lib); got != want {
		t.Fatalf("first compiled run differs from source\ngot  %s\nwant %s", got, want)
	}
	files := rubyCacheFiles(t, lib)
	if len(files) != 1 {
		t.Fatalf("compiled copies after first run: %v", files)
	}
	compiled, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got := run(lib); got != want {
			t.Fatalf("run from the compiled copy differs from source\ngot  %s\nwant %s", got, want)
		}
	}
	if again, err := os.ReadFile(files[0]); err != nil || !bytes.Equal(again, compiled) {
		t.Fatalf("compiled copy was rewritten (%v)", err)
	}
	if tmp, _ := filepath.Glob(filepath.Join(lib, "*.tmp")); len(tmp) != 0 {
		t.Fatalf("temporary files left: %v", tmp)
	}

	if err := os.WriteFile(files[0], []byte("not compiled ruby"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := run(lib); got != want {
		t.Fatalf("run with a damaged copy differs from source\ngot  %s\nwant %s", got, want)
	}
	if again, err := os.ReadFile(files[0]); err != nil || !bytes.Equal(again, compiled) {
		t.Fatalf("damaged copy was not replaced (%v)", err)
	}
}

func TestRubyShimUsesCompiledCopy(t *testing.T) {
	rubyBin := findRuby(t)
	lib, err := RubyLib(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	marker := "puts JSON.generate([DoppelShim.respond_to?(:compiled_marker), defined?(DoppelShim::INSTALLED)])"
	rubyInLib(t, rubyBin, lib, t.TempDir(), "require 'json'\n"+marker)
	files := rubyCacheFiles(t, lib)
	if len(files) != 1 {
		t.Fatalf("compiled copies: %v", files)
	}
	body := filepath.Join(lib, rubyBodyName)
	fake := filepath.Join(t.TempDir(), "fake.rb")
	if err := os.WriteFile(fake, []byte("module DoppelShim; INSTALLED = :compiled; def self.compiled_marker; end; end\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	forge := `
key = [ARGV[0], RUBY_ENGINE, RUBY_VERSION, RUBY_PATCHLEVEL, RUBY_REVISION, RUBY_PLATFORM,
       RubyVM::InstructionSequence.compile_option.sort].inspect
raise "key mismatch" unless RubyVM::InstructionSequence.load_from_binary_extra_data(File.binread(ARGV[2])) == key
File.binwrite(ARGV[2], RubyVM::InstructionSequence.compile_file(ARGV[1]).to_binary(key))
`
	if out, err := exec.Command(rubyBin, "-e", forge, body, fake, files[0]).CombinedOutput(); err != nil {
		t.Fatalf("forging compiled copy: %v\n%s", err, out)
	}
	if got := rubyInLib(t, rubyBin, lib, t.TempDir(), "require 'json'\n"+marker); got != `[true,"constant"]` {
		t.Fatalf("loader did not run the compiled copy: %s", got)
	}
	if got := rubyInLib(t, rubyBin, lib, t.TempDir(), "require 'json'\n"+marker, "DOPPEL_INTERNAL_RUBY_SHIM=source"); got != `[false,"constant"]` {
		t.Fatalf("source mode ran the compiled copy: %s", got)
	}
}

func TestRubyShimReadOnlyLib(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory the test user cannot write")
	}
	rubyBin := findRuby(t)
	lib, err := RubyLib(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(lib, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(lib, 0o755) })
	got := rubyInLib(t, rubyBin, lib, t.TempDir(), "puts Time.now.utc.year", "DOPPEL_CLOCK=2026-01-05T09:00:00Z")
	if got != "2026" {
		t.Fatalf("read-only shim directory: %s", got)
	}
	if files := rubyCacheFiles(t, lib); len(files) != 0 {
		t.Fatalf("wrote into a read-only directory: %v", files)
	}
}
