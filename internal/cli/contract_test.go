package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/engine"
)

func TestEveryCommandSupportsJSONErrors(t *testing.T) {
	for name := range commands {
		if name == "internal-http-capture" {
			continue
		}
		for _, args := range [][]string{
			{name, "--json", "--bogus-flag-test"},
			{"--json", name, "--bogus-flag-test"},
		} {
			var out, errBuf bytes.Buffer
			code := Main(args, &out, &errBuf)
			if code != ExitError {
				t.Errorf("%v: exit %d, want %d (out=%q err=%q)", args, code, ExitError, out.String(), errBuf.String())
			}
			if errBuf.Len() != 0 {
				t.Errorf("%v: unexpected stderr with --json: %q", args, errBuf.String())
			}
			var got struct {
				Error *engine.Error `json:"error"`
			}
			if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.Error == nil || got.Error.Code != engine.ErrUsage || got.Error.Message == "" {
				t.Errorf("%v: invalid JSON error output %q (%v)", args, out.String(), err)
			}
		}
	}
}

func TestSkillContract(t *testing.T) {
	skillPath := filepath.Join("..", "..", "integrations", "claude-code", "skills", "doppel-check", "SKILL.md")
	raw, err := os.ReadFile(skillPath)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	missingCfg := filepath.Join(tmp, "missing-doppel.json")
	expectFile := filepath.Join(tmp, "expected.json")
	if err := os.WriteFile(expectFile, []byte(`{"expect":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	shBlock := regexp.MustCompile("(?s)```sh\\r?\\n(.*?)```")
	optFlag := regexp.MustCompile(`\s*\[([^\]]+)\]`)
	for _, block := range shBlock.FindAllStringSubmatch(string(raw), -1) {
		for _, line := range strings.Split(block[1], "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "doppel ") {
				continue
			}
			cmdLine, _, _ := strings.Cut(line, ">")
			cmdLine = strings.TrimSpace(cmdLine)
			variants := []string{optFlag.ReplaceAllString(cmdLine, "")}
			if optFlag.MatchString(cmdLine) {
				variants = append(variants, optFlag.ReplaceAllString(cmdLine, " $1"))
			}
			for _, v := range variants {
				v = strings.ReplaceAll(v, `"$BASE/doppel.json"`, missingCfg)
				v = strings.ReplaceAll(v, `"$CODE"`, tmp)
				v = strings.ReplaceAll(v, "doppel-expected.json", expectFile)
				args := strings.Fields(v)[1:]
				hasJSON := slices.Contains(args, "--json") || slices.Contains(args, "-json")
				if !hasJSON && !slices.Contains(args, "--format") {
					args = append(args, "--json")
					hasJSON = true
				}
				var out, errBuf bytes.Buffer
				code := Main(args, &out, &errBuf)
				if hasJSON {
					var got struct {
						Error *engine.Error `json:"error"`
					}
					if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.Error == nil {
						t.Fatalf("command %v did not return JSON error on missing config: out=%q err=%q", args, out.String(), errBuf.String())
					}
					if got.Error.Code == engine.ErrUsage {
						t.Fatalf("SKILL.md command %v failed flag parsing: %s", args, got.Error.Message)
					}
				} else if code != ExitError || strings.Contains(errBuf.String(), "flag provided but not defined") || strings.Contains(errBuf.String(), "wrong number of arguments") {
					t.Fatalf("SKILL.md command %v failed flag parsing: code=%d err=%q", args, code, errBuf.String())
				}
			}
		}
	}

	errText := string(raw)
	for _, want := range []string{".error.code", ".error.message", ".check.scenarios"} {
		if !strings.Contains(errText, want) {
			t.Errorf("SKILL.md missing expected JSON path %q", want)
		}
	}
}
