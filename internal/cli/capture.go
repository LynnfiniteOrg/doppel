package cli

import (
	"context"
	"fmt"
	"os"
	"runtime"

	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/httpfake"
)

func (c *cmd) capture(ctx context.Context, args []string) int {
	if _, err := c.parse(args, 0, 0); err != nil {
		return c.fail(err)
	}
	if runtime.GOOS != "linux" || os.Getenv("DOPPEL_INTERNAL_CAPTURE_SERVER") != "1" {
		return c.fail(&engine.Error{Code: engine.ErrUsage, Message: "capture relay is internal to the isolated launcher"})
	}
	p, err := c.project()
	if err != nil {
		return c.fail(err)
	}
	origins := append([]string{}, httpfake.Origins(p.Config.Fakes[httpfake.Kind.Name])...)
	stop, err := httpfake.StartRelay(os.Getenv("DOPPEL_INTERNAL_CAPTURE_SOCKET"), origins)
	if err != nil {
		return c.fail(err)
	}
	defer stop()
	fmt.Fprintln(c.stdout, `{"ready":true}`)
	<-ctx.Done()
	return ExitOK
}
