package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"

	"github.com/LynnfiniteOrg/doppel/internal/dashboard"
	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/ui"
)

func (c *cmd) dashboard(ctx context.Context, args []string) int {
	listen := c.fs.String("listen", "127.0.0.1:7845", "")
	roots := []string{}
	c.fs.Func("root", "", func(value string) error { roots = append(roots, value); return nil })
	if _, err := c.parse(args, 0, 0); err != nil {
		return c.fail(err)
	}
	return c.served(dashboard.Serve(ctx, dashboard.Options{Listen: *listen, Roots: roots, Store: c.g.store}, func(s dashboard.Startup) error {
		return c.announce(s, s.URL)
	}))
}

func (c *cmd) ui(ctx context.Context, args []string) int {
	listen := c.fs.String("listen", "127.0.0.1:7846", "")
	if _, err := c.parse(args, 0, 0); err != nil {
		return c.fail(err)
	}
	p, err := c.project()
	if err != nil {
		return c.fail(err)
	}
	return c.served(ui.Serve(ctx, ui.Options{
		Listen:              *listen,
		ConfigPath:          filepath.Join(p.Config.Dir, p.ConfigFile),
		Store:               p.Store,
		RenderDiffMarkdown:  func(w io.Writer, r *diff.Report) { hideReport(w, r, renderMarkdown) },
		RenderCheckMarkdown: func(w io.Writer, r *engine.CheckResult) { hideCheck(w, r, renderCheckMarkdown) },
	}, func(s ui.Startup) error { return c.announce(s, s.URL) }))
}

func (c *cmd) announce(startup any, url string) error {
	if c.g.json {
		return json.NewEncoder(c.stdout).Encode(startup)
	}
	_, err := fmt.Fprintln(c.stdout, url)
	return err
}

func (c *cmd) served(err error) int {
	if err != nil {
		return c.fail(err)
	}
	return ExitOK
}
