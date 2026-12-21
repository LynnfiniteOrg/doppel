package shim

import (
	"os/exec"
	"testing"
	"time"
)

func BenchmarkNodeIdleWait(b *testing.B) {
	if _, err := exec.LookPath("node"); err != nil {
		b.Skip("node is not installed")
	}
	a := startIdleApp(b, `
		require("node:http").createServer((req, res) => res.end("ok")).listen(0, "127.0.0.1", () => console.log("ready"));
	`)
	a.line()
	if r := a.mon.Wait(5 * time.Second); !r.Idle {
		b.Fatalf("%+v", r)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if r := a.mon.Wait(5 * time.Second); !r.Idle {
			b.Fatalf("%+v", r)
		}
	}
}
