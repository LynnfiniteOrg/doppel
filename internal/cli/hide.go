package cli

import (
	"io"

	"github.com/LynnfiniteOrg/doppel/internal/credential"
	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
)

func hideReport(w io.Writer, r *diff.Report, render func(io.Writer, *diff.Report)) {
	credential.Render(w, r, func(r *diff.Report) { r.Summary = nil }, render)
}

func hideCheck(w io.Writer, r *engine.CheckResult, render func(io.Writer, *engine.CheckResult)) {
	credential.Render(w, r, func(r *engine.CheckResult) {
		r.Summary = nil
		for i := range r.Scenarios {
			r.Scenarios[i].Summary = nil
		}
	}, render)
}

func hideRun(w io.Writer, r *engine.RunResult, render func(io.Writer, *engine.RunResult)) {
	credential.Render(w, r, nil, render)
}
