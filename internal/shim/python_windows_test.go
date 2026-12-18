package shim

import (
	"context"
	"net"
	"strconv"
	"testing"

	"github.com/Microsoft/go-winio"
)

func dialTestAppSocket(ctx context.Context, path string) (net.Conn, error) {
	return winio.DialPipeContext(ctx, path)
}

func TestPythonProactorAppListener(t *testing.T) {
	const script = `
import asyncio, json, os, socket

addr = ("127.0.0.1", int(os.environ["DOPPEL_PORT"]))
async def echo(reader, writer):
    writer.write(await reader.readexactly(4))
    await writer.drain()
    writer.close()

def client():
    with socket.create_connection(addr, timeout=5) as sock:
        sock.sendall(b"ping")
        return sock.makefile("rb").read(4)

async def main():
    loop = asyncio.get_running_loop()
    async with await asyncio.start_server(echo, *addr):
        for _ in range(2):
            assert await loop.run_in_executor(None, client) == b"ping"

asyncio.run(main())
print(json.dumps({}))
`
	reserved, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer reserved.Close()
	port := reserved.Addr().(*net.TCPAddr).Port
	env := pythonEnv(t, "DOPPEL_APP_SOCKET="+appSocketPath(t), "DOPPEL_PORT="+strconv.Itoa(port))
	runPythonJSON(t, findPython(t), env, t.TempDir(), script)
}
