package shim

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/LynnfiniteOrg/doppel/internal/clock"
	"github.com/LynnfiniteOrg/doppel/internal/envvars"
	"github.com/LynnfiniteOrg/doppel/internal/shim/kernelstub"
)

var (
	probeOnce sync.Once
	probeErr  error
)

func KernelAvailable() error {
	probeOnce.Do(func() {
		self, err := os.Executable()
		if err != nil {
			probeErr = err
			return
		}
		const clock = "2001-02-03T04:05:06.5Z"
		cmd := exec.Command(self)
		cmd.Env = append(os.Environ(), kernelstub.ProbeVar+"=1")
		var out, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &stderr
		stop, err := Kernel{Clock: clock, Seed: "probe"}.Start(cmd)
		if err != nil {
			probeErr = err
			return
		}
		defer stop()
		if err := cmd.Wait(); err != nil {
			probeErr = fmt.Errorf("kernel shim probe: %w: %s", err, bytes.TrimSpace(stderr.Bytes()))
			return
		}
		want, _ := time.Parse(time.RFC3339Nano, clock)
		if got := strings.TrimSpace(out.String()); got != strconv.FormatInt(want.UnixNano(), 10) {
			probeErr = fmt.Errorf("kernel shim probe saw the clock %q, want %d", got, want.UnixNano())
		}
	})
	return probeErr
}

func (k Kernel) Start(cmd *exec.Cmd) (stop func(), err error) {
	if cmd.Err != nil {
		return nil, cmd.Err
	}
	if kernelstub.AuditArch == 0 {
		return nil, fmt.Errorf("no kernel shim on %s", runtime.GOARCH)
	}
	var now func() time.Time
	release := func() {}
	if k.Clock != "" {
		t, err := time.Parse(time.RFC3339Nano, k.Clock)
		if err != nil {
			return nil, fmt.Errorf("kernel shim clock: %w", err)
		}
		now = func() time.Time { return t }
		if k.ClockFile != "" {
			now, release = clock.Reader(k.ClockFile, t)
		}
	}
	started := false
	defer func() {
		if !started {
			release()
		}
	}()
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	sock := pair[0]
	sockOwned := true
	defer func() {
		if sockOwned {
			unix.Close(sock)
		}
	}()
	child := os.NewFile(uintptr(pair[1]), "kernel-shim")
	defer child.Close()

	target := cmd.Path
	cmd.Path = self
	cmd.Args = append([]string{self, target}, cmd.Args...)
	cmd.ExtraFiles = append(cmd.ExtraFiles, child)
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	clockFlag := "0"
	if now != nil {
		clockFlag = "1"
	}
	cmd.Env = append(cmd.Env, kernelstub.TraceVar+"="+strconv.Itoa(2+len(cmd.ExtraFiles))+","+clockFlag)

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start the kernel shim: %w", err)
	}
	child.Close()

	ss := newStreams(k.Seed, k.Request)
	listener := -1
	closeListener := func() {
		if listener >= 0 {
			unix.Close(listener)
			listener = -1
		}
	}
	rootPid := cmd.Process.Pid
	var ownStart uint64
	for doneHandshake := false; !doneHandshake; {
		kind, text, fd := receiveWait(sock)
		if fd >= 0 {
			if kind == 'F' && listener < 0 {
				listener = fd
			} else {
				unix.Close(fd)
			}
		}
		switch kind {
		case 'F':
		case 'R':
			rp, perr := strconv.Atoi(text)
			if perr != nil {
				closeListener()
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				return nil, errors.New("kernel shim: invalid root pid")
			}
			rootPid = rp
			ownStart, _, _ = processStat(rootPid)
			ss.add(procID{rootPid, ownStart}, ss.key, true)
			if err := kernelstub.SendmsgRetry(sock, ss.root.read(16), nil); err != nil {
				closeListener()
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				return nil, err
			}
		case 'W':
			if f, ok := cmd.Stderr.(*os.File); ok {
				fmt.Fprintf(f, "doppel: the kernel shim couldn't prepare %s, so it sees the real clock and may see real random bytes: %s\n", target, text)
			}
		case 'D':
			if listener < 0 {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				return nil, errors.New("kernel shim: the helper sent no listener")
			}
			doneHandshake = true
		case 'E':
			closeListener()
			_ = cmd.Wait()
			n, _ := strconv.Atoi(text)
			return nil, &os.PathError{Op: "fork/exec", Path: target, Err: syscall.Errno(n)}
		case 'S':
			closeListener()
			_ = cmd.Wait()
			return nil, errors.New("kernel shim: " + text)
		default:
			closeListener()
			waitErr := cmd.Wait()
			return nil, fmt.Errorf("kernel shim: the helper sent no listener (kind=%d, wait=%v)", kind, waitErr)
		}
	}

	sockOwned = false
	sv := &supervisor{listener: listener, execSock: sock, streams: ss, clock: now, done: release, own: rootPid, ownStart: ownStart}
	if err := sv.serve(); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, err
	}
	started = true
	return sv.stop, nil
}

func receiveWait(sock int) (byte, string, int) {
	buf, oob := make([]byte, 512), make([]byte, unix.CmsgSpace(4))
	for {
		n, oobn, _, _, err := unix.Recvmsg(sock, buf, oob, unix.MSG_CMSG_CLOEXEC)
		if err == unix.EINTR {
			continue
		}
		if err != nil || n == 0 {
			return 0, "", -1
		}
		fd := -1
		if msgs, err := unix.ParseSocketControlMessage(oob[:oobn]); err == nil && len(msgs) > 0 {
			if fds, err := unix.ParseUnixRights(&msgs[0]); err == nil && len(fds) > 0 {
				fd = fds[0]
			}
		}
		return buf[0], string(buf[1:n]), fd
	}
}

type supervisor struct {
	listener int
	execSock int
	streams  *streams
	own      int
	ownStart uint64
	clock    func() time.Time
	done     func()
	mu       sync.Mutex
	wake     int
	closed   bool
}

type seccompData struct {
	Nr   int32
	Arch uint32
	IP   uint64
	Args [6]uint64
}

type seccompNotif struct {
	ID    uint64
	Pid   uint32
	Flags uint32
	Data  seccompData
}

type seccompNotifResp struct {
	ID    uint64
	Val   int64
	Error int32
	Flags uint32
}

func (sv *supervisor) serve() error {
	wake, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
	if err != nil {
		unix.Close(sv.listener)
		if sv.execSock >= 0 {
			unix.Close(sv.execSock)
		}
		return err
	}
	sv.wake = wake
	go func() {
		defer func() {
			sv.done()
			unix.Close(sv.listener)
			if sv.execSock >= 0 {
				unix.Close(sv.execSock)
			}
			sv.mu.Lock()
			unix.Close(sv.wake)
			sv.closed = true
			sv.mu.Unlock()
		}()
		fds := []unix.PollFd{
			{Fd: int32(sv.listener), Events: unix.POLLIN},
			{Fd: int32(sv.wake), Events: unix.POLLIN},
			{Fd: int32(sv.execSock), Events: unix.POLLIN},
		}
		for {
			fds[0].Revents, fds[1].Revents, fds[2].Revents = 0, 0, 0
			if _, err := unix.Poll(fds, -1); err != nil {
				if err == unix.EINTR {
					continue
				}
				return
			}
			if fds[1].Revents != 0 {
				return
			}
			if fds[0].Revents&unix.POLLIN != 0 {
				sv.answer()
			} else if fds[0].Revents != 0 {
				return
			}
			if fds[2].Fd >= 0 {
				if fds[2].Revents&unix.POLLIN != 0 {
					if !sv.answerExec() {
						fds[2].Fd = -1
					}
				} else if fds[2].Revents != 0 {
					unix.Close(sv.execSock)
					sv.execSock = -1
					fds[2].Fd = -1
				}
			}
		}
	}()
	return nil
}

func (sv *supervisor) answerExec() bool {
	kind, text, fd := receiveWait(sv.execSock)
	if fd >= 0 {
		unix.Close(fd)
	}
	if kind == 'X' {
		tid, err := strconv.Atoi(text)
		var b []byte
		if err == nil {
			b = sv.streamForExec(tid).read(16)
		} else {
			b = sv.streams.root.read(16)
		}
		if kernelstub.SendmsgRetry(sv.execSock, b, nil) == nil {
			return true
		}
	}
	unix.Close(sv.execSock)
	sv.execSock = -1
	return false
}

func (sv *supervisor) stop() {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	if !sv.closed {
		var one [8]byte
		binary.NativeEndian.PutUint64(one[:], 1)
		_, _ = unix.Write(sv.wake, one[:])
	}
}

func ioctl(fd int, req uint, arg unsafe.Pointer) error {
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(req), uintptr(arg)); errno != 0 {
		return errno
	}
	return nil
}

func (sv *supervisor) answer() {
	var n seccompNotif
	if err := ioctl(sv.listener, unix.SECCOMP_IOCTL_NOTIF_RECV, unsafe.Pointer(&n)); err != nil {
		return
	}
	resp := seccompNotifResp{ID: n.ID}
	args := n.Data.Args
	var out []byte
	var addr uint64
	switch int(n.Data.Nr) {
	case kernelstub.SysGetrandom:
		size := int(min(args[1], 1<<20))
		s, worker := sv.streamOf(int(n.Pid))
		out, addr, resp.Val = s.getrandom(size, uint32(args[2]), worker), args[0], int64(size)
	case kernelstub.SysClockGettime:
		now := sv.clock()
		out, addr = make([]byte, 16), args[1]
		binary.LittleEndian.PutUint64(out, uint64(now.Unix()))
		binary.LittleEndian.PutUint64(out[8:], uint64(now.Nanosecond()))
	case kernelstub.SysGettimeofday:
		if args[1] != 0 {
			_ = sv.write(n, args[1], make([]byte, 8))
		}
		if args[0] != 0 {
			now := sv.clock()
			out, addr = make([]byte, 16), args[0]
			binary.LittleEndian.PutUint64(out, uint64(now.Unix()))
			binary.LittleEndian.PutUint64(out[8:], uint64(now.Nanosecond()/1000))
		}
	case kernelstub.SysTime:
		resp.Val = sv.clock().Unix()
		if args[0] != 0 {
			out, addr = make([]byte, 8), args[0]
			binary.LittleEndian.PutUint64(out, uint64(resp.Val))
		}
	default:
		resp.Flags = unix.SECCOMP_USER_NOTIF_FLAG_CONTINUE
	}
	if out != nil {
		if err := sv.write(n, addr, out); err != nil {
			resp = seccompNotifResp{ID: n.ID, Flags: unix.SECCOMP_USER_NOTIF_FLAG_CONTINUE}
		}
	}
	_ = ioctl(sv.listener, unix.SECCOMP_IOCTL_NOTIF_SEND, unsafe.Pointer(&resp))
}

func (sv *supervisor) streamOf(tid int) (*stream, string) {
	pid, worker, err := threadGroup(tid)
	if err != nil {
		return sv.streams.root, ""
	}
	start, leader, err := processStat(pid)
	if err != nil {
		return sv.streams.root, ""
	}
	if tid == pid || worker == leader {
		worker = ""
	}
	id := procID{pid, start}
	if s, ok := sv.streams.known(id); ok {
		return s, worker
	}
	return sv.streams.add(id, startKey(pid), pid == sv.own && start == sv.ownStart), worker
}

func (sv *supervisor) streamForExec(tid int) *stream {
	pid, _, err := threadGroup(tid)
	if err != nil {
		pid = tid
	}
	start, _, err := processStat(pid)
	if err != nil {
		return sv.streams.root
	}
	id := procID{pid, start}
	return sv.streams.rekey(id, startKey(pid), pid == sv.own && start == sv.ownStart)
}

func threadGroup(tid int) (int, string, error) {
	status, err := os.ReadFile("/proc/" + strconv.Itoa(tid) + "/status")
	if err != nil {
		return 0, "", err
	}
	var name string
	for line := range strings.SplitSeq(string(status), "\n") {
		if v, ok := strings.CutPrefix(line, "Name:"); ok {
			name = strings.TrimSpace(v)
		}
		if v, ok := strings.CutPrefix(line, "Tgid:"); ok {
			pid, err := strconv.Atoi(strings.TrimSpace(v))
			return pid, name, err
		}
	}
	return 0, "", fmt.Errorf("no Tgid in /proc/%d/status", tid)
}

func processStat(pid int) (uint64, string, error) {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, "", err
	}
	open := bytes.IndexByte(stat, '(')
	i := bytes.LastIndexByte(stat, ')')
	fields := strings.Fields(string(stat[i+1:]))
	if open < 0 || i <= open || len(fields) < 20 {
		return 0, "", fmt.Errorf("short /proc/%d/stat", pid)
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	return start, string(stat[open+1 : i]), err
}

func startKey(pid int) string {
	env, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	if err != nil {
		return ""
	}
	for _, kv := range bytes.Split(env, []byte{0}) {
		if v, ok := bytes.CutPrefix(kv, []byte(envvars.Seed+"=")); ok {
			return string(v)
		}
	}
	return ""
}

func (sv *supervisor) write(n seccompNotif, addr uint64, b []byte) error {
	mem, err := os.OpenFile("/proc/"+strconv.Itoa(int(n.Pid))+"/mem", os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer mem.Close()
	id := n.ID
	if err := ioctl(sv.listener, unix.SECCOMP_IOCTL_NOTIF_ID_VALID, unsafe.Pointer(&id)); err != nil {
		return err
	}
	_, err = mem.WriteAt(b, int64(addr))
	return err
}
