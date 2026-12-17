package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
)

func (c *cmd) pool(ctx context.Context, args []string) int {
	snapshot := c.fs.String("snapshot", "", "")
	size := c.fs.Int("size", 0, "")
	pos, err := c.parse(args, 0, 1)
	if err != nil {
		return c.fail(err)
	}
	if len(pos) == 0 {
		return c.fail(&engine.Error{Code: engine.ErrUsage, Message: "pool needs a subcommand: status, warm or clear"})
	}
	sizeSet := false
	c.fs.Visit(func(f *flag.Flag) {
		if f.Name == "size" {
			sizeSet = true
		}
	})
	sub := pos[0]
	switch sub {
	case "status":
		if sizeSet {
			return c.fail(&engine.Error{Code: engine.ErrUsage, Message: "pool status does not accept --size"})
		}
		p, exit, done := c.open(ctx, nil)
		if done {
			return exit
		}
		statuses, err := p.PoolStatus(ctx, *snapshot)
		if err != nil {
			return c.fail(err)
		}
		return c.print(map[string]any{"pool": statuses}, func(w io.Writer) {
			if len(statuses) == 0 {
				fmt.Fprintln(w, "no snapshots or warmed fork pools")
				return
			}
			tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "SNAPSHOT\tREADY\tTARGET\tSTALE_ENTRIES\tDISK\tSTALE")
			for _, st := range statuses {
				fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%s\t%s\n", st.Snapshot, st.Ready, st.Target, st.StaleEntries, formatBytes(st.DiskBytes), staleText(st.Stale, st.StaleInputs))
			}
			tw.Flush()
		})
	case "warm":
		var sizeOpt *int
		if sizeSet {
			if *size < 0 || *size > config.MaxPoolSize {
				return c.fail(&engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("--size must be between 0 and %d", config.MaxPoolSize)})
			}
			v := *size
			sizeOpt = &v
		}
		p, exit, done := c.open(ctx, nil)
		if done {
			return exit
		}
		res, err := p.PoolWarm(ctx, engine.PoolWarmOptions{Snapshot: *snapshot, Size: sizeOpt})
		if err != nil {
			return c.fail(err)
		}
		return c.print(res, func(w io.Writer) {
			fmt.Fprintf(w, "warmed pool for %s: %d/%d ready (%d created, %d invalidated, %s, %s)\n", res.Snapshot, res.Ready, res.Target, res.Created, res.Invalidated, formatBytes(res.DiskBytes), ms(res.DurationMS))
		})
	case "clear":
		if sizeSet {
			return c.fail(&engine.Error{Code: engine.ErrUsage, Message: "pool clear does not accept --size"})
		}
		p, exit, done := c.open(ctx, nil)
		if done {
			return exit
		}
		res, err := p.PoolClear(ctx, *snapshot)
		if err != nil {
			return c.fail(err)
		}
		return c.print(res, func(w io.Writer) {
			fmt.Fprintf(w, "cleared %d pooled %s (%s freed)\n", res.Removed, pluralForm(res.Removed, "fork", "forks"), formatBytes(res.FreedBytes))
		})
	default:
		return c.fail(&engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("unknown pool subcommand %q; want status, warm or clear", sub)})
	}
}

func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 4; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func formatDeltaBytes(n int64) string {
	if n > 0 {
		return "+" + formatBytes(n)
	}
	if n < 0 {
		return "-" + formatBytes(-n)
	}
	return "0 B"
}
