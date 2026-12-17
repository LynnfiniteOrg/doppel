package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/projectinit"
)

func (c *cmd) initCmd(_ context.Context, args []string) int {
	dryRun := c.fs.Bool("dry-run", false, "")
	force := c.fs.Bool("force", false, "")
	pos, err := c.parse(args, 0, 1)
	if err != nil {
		return c.fail(err)
	}
	dir := "."
	if len(pos) == 1 {
		dir = pos[0]
	}
	res, err := projectinit.Run(projectinit.Options{
		Dir:        dir,
		ConfigPath: c.g.config,
		DryRun:     *dryRun,
		Force:      *force,
	})
	if err != nil {
		return c.fail(err)
	}
	return c.print(res, func(w io.Writer) {
		renderInit(w, res)
	})
}

func renderInit(w io.Writer, res *projectinit.Result) {
	header := "doppel init"
	if res.DryRun {
		header += " (dry-run)"
	}
	fmt.Fprintf(w, "%s: %s\n", header, terminalName(res.Dir))
	d := res.Detected
	fmt.Fprintf(w, "  runtime:    %s (%s)\n", terminalName(d.Runtime), terminalName(d.Language))
	if len(d.Frameworks) > 0 {
		fmt.Fprintf(w, "  frameworks: %s\n", terminalName(strings.Join(d.Frameworks, ", ")))
	}
	if len(d.Databases) > 0 {
		parts := make([]string, len(d.Databases))
		for i, db := range d.Databases {
			if db.ORM != "" {
				parts[i] = fmt.Sprintf("%s (%s)", db.Type, db.ORM)
			} else {
				parts[i] = db.Type
			}
		}
		fmt.Fprintf(w, "  databases:  %s\n", terminalName(strings.Join(parts, ", ")))
	}
	if len(d.Services) > 0 {
		parts := make([]string, len(d.Services))
		for i, svc := range d.Services {
			if svc.Fake != "" {
				parts[i] = fmt.Sprintf("%s -> fakes.%s", svc.Name, svc.Fake)
			} else {
				parts[i] = svc.Name + " (manual)"
			}
		}
		fmt.Fprintf(w, "  services:   %s\n", terminalName(strings.Join(parts, ", ")))
	}
	fmt.Fprintf(w, "  ready path: %s\n", terminalName(d.ReadyPath))

	fmt.Fprintln(w, "\nfiles:")
	for _, f := range res.Files {
		fmt.Fprintf(w, "  %-16s %s (%s)\n", f.Action, terminalName(f.Path), f.Kind)
	}
	if len(res.ManualSteps) > 0 {
		fmt.Fprintln(w, "\nnext steps (manual wiring):")
		for i, step := range res.ManualSteps {
			fmt.Fprintf(w, "  %d. %s\n", i+1, terminalName(step))
		}
	}
	for _, warning := range res.Warnings {
		fmt.Fprintf(w, "\nwarning: %s\n", terminalName(warning))
	}
}
