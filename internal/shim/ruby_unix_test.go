//go:build unix

package shim

import (
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestRubyAppSocket(t *testing.T) {
	ruby := findRuby(t)
	occupied, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	_, port, _ := net.SplitHostPort(occupied.Addr().String())
	for name, script := range map[string]string{
		"TCPServer": `
server = nil
TCPServer.open(port) do |s|
  server = s
  raise unless s.local_address.unix_path == path
  TCPSocket.open("localhost", port) do |c|
    c.puts "hi"
    raise unless s.accept.gets == "hi\n"
  end
end
raise unless server.closed?
`,
		"Socket": `
Socket.tcp_server_sockets("127.0.0.1", port.to_i) do |sockets|
  raise unless sockets.size == 1 && sockets.first.local_address.unix_path == path
  Socket.tcp("::1", port) do |c|
    c.puts "hi"
    raise unless sockets.first.accept.first.gets == "hi\n"
  end
end
`,
	} {
		t.Run(name, func(t *testing.T) {
			runRuby(t, ruby, "", `
require "socket"
port, path = ENV.values_at("DOPPEL_PORT", "DOPPEL_APP_SOCKET")
TCPServer.open("127.0.0.1", 0) do |other|
  raise unless other.local_address.ip?
  TCPSocket.open("127.0.0.1", other.addr[1]) { |c| raise unless c.remote_address.ip? }
end
`+script, "DOPPEL_PORT="+port, "DOPPEL_APP_SOCKET="+appSocketPath(t))
		})
	}
}

func TestRubyAcknowledgesCompileCacheFlush(t *testing.T) {
	ruby := findRuby(t)
	a := startIdleProcess(t, func(_ string, env []string) *exec.Cmd {
		return rubyCommand(t, ruby, "STDIN.gets", env...)
	})
	for deadline := time.Now().Add(5 * time.Second); a.mon.Connected() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("Ruby never connected to the control socket")
		}
	}
	const limit = 2 * time.Second
	start := time.Now()
	a.mon.Flush(limit)
	if time.Since(start) >= limit || a.mon.Connected() != 1 {
		t.Fatal("Ruby failed to acknowledge flush on the live control socket")
	}
}

func TestRubyHTTPIdle(t *testing.T) {
	ruby := findRuby(t)
	for _, server := range []string{"webrick", "puma"} {
		t.Run(server, func(t *testing.T) {
			if err := exec.Command(ruby, "-r"+server, "-e", "exit").Run(); err != nil {
				t.Skipf("%s is unavailable", server)
			}
			path := appSocketPath(t)
			a := startIdleProcess(t, func(_ string, env []string) *exec.Cmd {
				return rubyCommand(t, ruby, rubyHTTPApp, append(env, "SERVER="+server,
					"DOPPEL_APP_SOCKET="+path, "DOPPEL_PORT=45678", "PORT=45678")...)
			})
			expect := func(want string) {
				t.Helper()
				if got := a.line(); got != want {
					t.Fatalf("got %q, want %q", got, want)
				}
			}
			idle := func() {
				t.Helper()
				if r := a.mon.Wait(5 * time.Second); !r.Idle || a.mon.Connected() != 1 {
					t.Fatalf("expected one idle process, got %d, %+v", a.mon.Connected(), r)
				}
			}
			expect("ready")
			idle()
			a.say("start")
			for _, phase := range []string{"handler", "body"} {
				expect(phase)
				r := a.mon.Wait(250 * time.Millisecond)
				pending := strings.Join(r.Pending, ", ")
				if r.Idle || !strings.Contains(pending, "incoming request GET /hold") ||
					!strings.Contains(pending, "outgoing request GET /hold") {
					t.Fatalf("%s should still be busy: %+v", phase, r)
				}
				a.say("resume")
			}
			expect("200 ok")
			idle()
			a.say("next")
			expect("unnumbered")
			expect("500")
			idle()
		})
	}
}

const rubyHTTPApp = `
require ENV.fetch("SERVER")
require "net/http"
$stdout.sync = true
port = Integer(ENV.fetch("PORT"))
def handle(path, header)
  raise "internal header leaked" if header
  key = Thread.current[:_doppel_request]
  raise "missing webhook stream" if path == "/hold" && key != "1.w2"
  if path == "/error"
    puts key || "unnumbered"
    raise "handler failed"
  end
  puts "handler"
  STDIN.gets
end
def body
  raise "request stream ended early" unless Thread.current[:_doppel_request] == "1.w2"
  puts "body"
  STDIN.gets
  "ok"
end
if defined?(WEBrick)
  server = WEBrick::HTTPServer.new(Port: port, BindAddress: "127.0.0.1", AccessLog: [])
  server.mount_proc("/") do |req, res|
    handle(req.path, req["Doppel-Request"])
    res.chunked = true
    res.body = proc { |io| io.write(body) }
  end
  Thread.new { server.start }
else
  server = Puma::Server.new(lambda do |env|
    handle(env["PATH_INFO"], env["HTTP_DOPPEL_REQUEST"])
    [200, {}, Enumerator.new { |out| out << body }]
  end)
  server.add_tcp_listener("localhost", port)
  server.run
end
puts "ready"
STDIN.gets
Net::HTTP.start("127.0.0.1", port, nil) do |http|
  res = http.get("/hold", "Doppel-Request" => "1.w2")
  puts "#{res.code} #{res.body}"
  STDIN.gets
  puts http.get("/error").code
  STDIN.gets
end
`
