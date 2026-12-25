package ui

import (
	"bytes"
	"fmt"
	"io"
	"net/http"

	"github.com/LynnfiniteOrg/doppel/internal/credential"
	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
)

func checkRenderable(chk *engine.CheckResult) bool {
	if len(chk.Scenarios) <= 1 {
		return chk.Diff != nil
	}
	for _, sc := range chk.Scenarios {
		if sc.Diff == nil {
			return false
		}
	}
	return true
}

func (a *app) handleMarkdown(w http.ResponseWriter, r *http.Request) error {
	req, err := decodeJSON[comparisonReq](w, r, 8<<20)
	if err != nil {
		return err
	}
	chk, rep := a.resolveComparisonTarget(req)
	var buf bytes.Buffer
	reply := func(render func(io.Writer)) error {
		render(&buf)
		return sendJSON(w, map[string]string{"markdown": buf.String()})
	}
	if chk != nil {
		if len(chk.Scenarios) == 1 && chk.Diff == nil && chk.Scenarios[0].Diff != nil {
			sc := chk.Scenarios[0]
			chk.Diff = sc.Diff
			if chk.Base == nil {
				chk.Base = sc.Base
			}
			if chk.Branch == nil {
				chk.Branch = sc.Branch
			}
		}
		if !checkRenderable(chk) {
			return httpErr(http.StatusBadRequest, "check result must include diff payload")
		}
		if a.renderCheckMD != nil {
			return reply(func(w io.Writer) { a.renderCheckMD(w, chk) })
		}
		if rep = chk.Diff; rep == nil {
			rep = chk.Scenarios[0].Diff
		}
	}
	if rep == nil {
		return httpErr(http.StatusBadRequest, "check, report, job_id, or valid comparison_id is required")
	}
	if a.renderDiffMD != nil {
		return reply(func(w io.Writer) { a.renderDiffMD(w, rep) })
	}
	return reply(func(w io.Writer) { credential.Render(w, rep, nil, fallbackDiffMarkdown) })
}

func fallbackDiffMarkdown(w io.Writer, r *diff.Report) {
	if r.Equal {
		fmt.Fprintf(w, "**No behavior change.**\n\nbase (`%s`) branch (`%s`)\n", r.A, r.B)
		return
	}
	fmt.Fprintf(w, "**Behavior changed.**\n\nbase (`%s`) branch (`%s`)\n", r.A, r.B)
}
