package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/scenario"
)

func (c *cmd) scenario(_ context.Context, args []string) int {
	from := c.fs.String("from", "", "")
	out := c.fs.String("out", "", "")
	if _, err := c.parse(args, 0, 0); err != nil {
		return c.fail(err)
	}
	if *from == "" || *out == "" {
		return c.fail(&engine.Error{Code: engine.ErrUsage, Message: "scenario needs --from <calls.jsonl> and --out <scenario.json>"})
	}
	calls, err := record.Load(*from)
	if err != nil {
		return c.fail(err)
	}
	file, result, err := scenario.Export(calls)
	if err != nil {
		return c.fail(&engine.Error{Code: engine.ErrScenarioExportFailed, Message: err.Error()})
	}
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return c.fail(err)
	}
	f, err := os.OpenFile(*out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return c.fail(err)
	}
	_, err = f.Write(append(data, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(*out)
		return c.fail(err)
	}
	path, err := filepath.Abs(*out)
	if err != nil {
		return c.fail(err)
	}
	return c.print(struct {
		Path string `json:"path"`
		scenario.ExportResult
	}{path, result}, func(w io.Writer) {
		fmt.Fprintf(w, "scenario %s: %d requests, %d response bindings\n", path, result.Steps, result.Bindings)
		for _, warning := range result.Warnings {
			fmt.Fprintln(w, "warning:", warning)
		}
	})
}
