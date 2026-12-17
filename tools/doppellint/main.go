package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

type cliError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	asJSON := false
	root := "."
	var positional int
	var unknownFlag string
	for _, a := range args {
		switch {
		case a == "--json" || a == "-json":
			asJSON = true
		case a == "--":
		case strings.HasPrefix(a, "-"):
			if unknownFlag == "" {
				unknownFlag = a
			}
		default:
			root = a
			positional++
		}
	}
	emit := func(v any) {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(v)
	}
	fail := func(code, msg string) int {
		if asJSON {
			emit(map[string]any{"ok": false, "error": cliError{Code: code, Message: msg}})
		} else {
			fmt.Fprintln(stderr, "doppellint:", msg)
		}
		return 2
	}
	if unknownFlag != "" {
		return fail("usage", fmt.Sprintf("unknown flag %q; usage: doppellint [--json] [dir]", unknownFlag))
	}
	if positional > 1 {
		return fail("usage", "expected at most one directory argument; usage: doppellint [--json] [dir]")
	}
	findings, err := Check(root)
	if err != nil {
		return fail("error", err.Error())
	}
	if asJSON {
		if findings == nil {
			findings = []Finding{}
		}
		emit(map[string]any{"ok": len(findings) == 0, "findings": findings})
	} else {
		for _, f := range findings {
			fmt.Fprintln(stderr, f.String())
		}
	}
	if len(findings) > 0 {
		return 1
	}
	return 0
}
