package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/engine"
)

func TestExpectFlagErrors(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "expect.json")
	if err := os.WriteFile(file, []byte(`{"expect":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		code engine.ErrorCode
	}{
		{[]string{"diff", "a", "b", "--expect", file, "--expect", file}, engine.ErrUsage},
		{[]string{"check", "--code", dir, "--expect=" + file, "--expect", file}, engine.ErrUsage},
		{[]string{"diff", "a", "b", "--expect", ""}, engine.ErrUsage},
		{[]string{"diff", "a", "b", "--expect", filepath.Join(dir, "missing.json")}, engine.ErrExpectNotFound},
		{[]string{"check", "--code", dir, "--expect", dir}, engine.ErrExpectInvalid},
	} {
		var out, stderr bytes.Buffer
		if code := Main(append(tc.args, "--json"), &out, &stderr); code != ExitError {
			t.Fatalf("%v: exit %d: %s", tc.args, code, out.String())
		}
		var got struct {
			Error engine.Error `json:"error"`
		}
		if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.Error.Code != tc.code {
			t.Fatalf("%v: want %s: %s %v", tc.args, tc.code, out.String(), err)
		}
	}
}
