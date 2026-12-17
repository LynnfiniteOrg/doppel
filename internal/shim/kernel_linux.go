package shim

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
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
)

const (
	traceVar = "DOPPEL_INTERNAL_KERNEL_TRACE"
	execVar  = "DOPPEL_INTERNAL_KERNEL_EXEC"
	probeVar = "DOPPEL_INTERNAL_KERNEL_PROBE"
)

var (
	sysGetrandom, sysClockGettime, sysGettimeofday, sysTime int
	auditArch                                               uint32
)

func init() {
	switch runtime.GOARCH {
	case "amd64":
		sysGetrandom, sysClockGettime, sysGettimeofday, sysTime = 318, 228, 96, 201
		auditArch = unix.AUDIT_ARCH_X86_64
	case "arm64":
		sysGetrandom, sysClockGettime, sysGettimeofday, sysTime = 278, 113, 169, -1
		auditArch = unix.AUDIT_ARCH_AARCH64
	}
	if v, ok := os.LookupEnv(traceVar); ok {
		tracer(v)
	}
	if v, ok := os.LookupEnv(execVar); ok {
		helper(v)
	}
	if _, ok := os.LookupEnv(probeVar); ok {
		buf := make([]byte, 8)
		if _, err := unix.Getrandom(buf, 0); err != nil {
			fmt.Fprintln(os.Stderr, "getrandom:", err)
			os.Exit(1)
		}
		fmt.Println(time.Now().UnixNano())
		os.Exit(0)
	}
}

func sendmsgRetry(fd int, p, oob []byte) error {
	for {
		err := unix.Sendmsg(fd, p, oob, nil, 0)
		if err != unix.EINTR {
			return err
		}
	}
}

func helper(v string) {
	runtime.LockOSThread()
	fdText, clockFlag, _ := strings.Cut(v, ",")
	sock, err := strconv.Atoi(fdText)
	if err != nil || len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "doppel: bad kernel shim helper invocation")
		os.Exit(127)
	}
	unix.CloseOnExec(sock)
	syncFd := sock + 1
	unix.CloseOnExec(syncFd)
	readyFd := sock + 2
	unix.CloseOnExec(readyFd)
	_ = unix.Close(readyFd)
	var b [1]byte
	for {
		n, rerr := unix.Read(syncFd, b[:])
		if rerr == unix.EINTR {
			continue
		}
		if n == 0 || rerr != nil {
			break
		}
	}
	_ = unix.Close(syncFd)
	env := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, execVar+"=") {
			env = append(env, kv)
		}
	}
	listener, err := installFilter(clockFlag == "1")
	if err != nil {
		_ = sendmsgRetry(sock, []byte("S"+err.Error()), nil)
		os.Exit(127)
	}
	if err := sendmsgRetry(sock, []byte("F"), unix.UnixRights(listener)); err != nil {
		_ = sendmsgRetry(sock, []byte("Ssendmsg listener: "+err.Error()), nil)
		os.Exit(127)
	}
	unix.Close(listener)
	err = unix.Exec(os.Args[1], os.Args[2:], env)
	errno, ok := err.(syscall.Errno)
	if !ok {
		errno = unix.ENOEXEC
	}
	_ = sendmsgRetry(sock, []byte("E"+strconv.Itoa(int(errno))), nil)
	os.Exit(127)
}

func ptraceCall(req, pid int, addr, data uintptr) error {
	if _, _, errno := unix.Syscall6(unix.SYS_PTRACE, uintptr(req), uintptr(pid), addr, data, 0, 0); errno != 0 {
		return errno
	}
	return nil
}

func tracer(v string) {
	runtime.LockOSThread()
	fdText, clockFlag, _ := strings.Cut(v, ",")
	sock, err := strconv.Atoi(fdText)
	if err != nil || len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "doppel: bad kernel shim tracer invocation")
		os.Exit(127)
	}
	unix.CloseOnExec(sock)
	sigCh := make(chan os.Signal, 8)
	signal.Notify(sigCh)
	go func() {
		for range sigCh {
		}
	}()
	self, err := os.Executable()
	if err != nil {
		_ = unix.Sendmsg(sock, []byte("S"+err.Error()), nil, nil, 0)
		os.Exit(127)
	}
	dupSock, err := unix.FcntlInt(uintptr(sock), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		_ = unix.Sendmsg(sock, []byte("S"+err.Error()), nil, nil, 0)
		os.Exit(127)
	}
	var syncPipe [2]int
	if err := unix.Pipe2(syncPipe[:], unix.O_CLOEXEC); err != nil {
		unix.Close(dupSock)
		_ = sendmsgRetry(sock, []byte("S"+err.Error()), nil)
		os.Exit(127)
	}
	var readyPipe [2]int
	if err := unix.Pipe2(readyPipe[:], unix.O_CLOEXEC); err != nil {
		unix.Close(dupSock)
		unix.Close(syncPipe[0])
		unix.Close(syncPipe[1])
		_ = sendmsgRetry(sock, []byte("S"+err.Error()), nil)
		os.Exit(127)
	}
	sockFile := os.NewFile(uintptr(dupSock), "kernel-shim-helper")
	syncReadFile := os.NewFile(uintptr(syncPipe[0]), "kernel-shim-sync")
	readyWriteFile := os.NewFile(uintptr(readyPipe[1]), "kernel-shim-ready")
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, traceVar+"=") {
			env = append(env, kv)
		}
	}
	env = append(env, execVar+"=3,"+clockFlag)
	execCmd := exec.Command(self, os.Args[1:]...)
	execCmd.Stdin, execCmd.Stdout, execCmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	execCmd.ExtraFiles = []*os.File{sockFile, syncReadFile, readyWriteFile}
	execCmd.Env = env
	devNull, _ := unix.Open("/dev/null", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err := execCmd.Start(); err != nil {
		sockFile.Close()
		syncReadFile.Close()
		readyWriteFile.Close()
		unix.Close(syncPipe[1])
		unix.Close(readyPipe[0])
		if devNull > 2 {
			unix.Close(devNull)
		}
		_ = sendmsgRetry(sock, []byte("S"+err.Error()), nil)
		os.Exit(127)
	}
	sockFile.Close()
	syncReadFile.Close()
	readyWriteFile.Close()
	if devNull >= 0 {
		_ = unix.Dup2(devNull, 0)
		_ = unix.Dup2(devNull, 1)
		_ = unix.Dup2(devNull, 2)
		if devNull > 2 {
			unix.Close(devNull)
		}
	}
	var rb [1]byte
	for {
		n, rerr := unix.Read(readyPipe[0], rb[:])
		if rerr == unix.EINTR {
			continue
		}
		if n == 0 || rerr != nil {
			break
		}
	}
	_ = unix.Close(readyPipe[0])
	rootPid := execCmd.Process.Pid
	waitTid := func(target int) (int, unix.WaitStatus, error) {
		var ws unix.WaitStatus
		for {
			pid, err := unix.Wait4(target, &ws, unix.WALL, nil)
			if err != unix.EINTR {
				return pid, ws, err
			}
		}
	}
	const initPtraceOpts = unix.PTRACE_O_TRACEEXEC | unix.PTRACE_O_EXITKILL
	const ptraceOpts = unix.PTRACE_O_TRACEEXEC | unix.PTRACE_O_TRACEFORK | unix.PTRACE_O_TRACEVFORK | unix.PTRACE_O_TRACECLONE | unix.PTRACE_O_EXITKILL
	if err := ptraceCall(unix.PTRACE_SEIZE, rootPid, 0, uintptr(initPtraceOpts)); err != nil {
		unix.Close(syncPipe[1])
		_ = unix.Kill(rootPid, unix.SIGKILL)
		_, _, _ = waitTid(rootPid)
		_ = sendmsgRetry(sock, []byte("Sptrace seize: "+err.Error()), nil)
		os.Exit(127)
	}
	unix.Close(syncPipe[1])
	firstExec := true
	cont := func(tid, sig int) {
		_ = unix.PtraceCont(tid, sig)
	}
	for {
		tid, ws, err := waitTid(-1)
		if err != nil {
			if err == unix.ECHILD {
				os.Exit(0)
			}
			if firstExec {
				_ = sendmsgRetry(sock, []byte("Swait: "+err.Error()), nil)
			}
			os.Exit(127)
		}
		if ws.Exited() || ws.Signaled() {
			if tid == rootPid {
				if firstExec {
					if ws.Exited() {
						_ = sendmsgRetry(sock, []byte(fmt.Sprintf("Shelper exited with status %d before exec", ws.ExitStatus())), nil)
					} else {
						_ = sendmsgRetry(sock, []byte(fmt.Sprintf("Shelper killed by signal %v before exec", ws.Signal())), nil)
					}
				}
				unix.Close(sock)
				if ws.Exited() {
					os.Exit(ws.ExitStatus())
				}
				sig := ws.Signal()
				switch sig {
				case unix.SIGQUIT, unix.SIGABRT, unix.SIGSEGV, unix.SIGBUS, unix.SIGFPE, unix.SIGILL:
					os.Exit(128 + int(sig))
				default:
					signal.Reset(sig)
					_ = unix.Kill(os.Getpid(), sig)
					os.Exit(128 + int(sig))
				}
			}
			continue
		}
		if !ws.Stopped() {
			continue
		}
		sig := ws.StopSignal()
		event := int(ws>>16) & 0xff
		switch {
		case sig == unix.SIGTRAP && event == unix.PTRACE_EVENT_EXEC:
			if firstExec && tid == rootPid {
				firstExec = false
				if err := ptraceCall(unix.PTRACE_SETOPTIONS, tid, 0, uintptr(ptraceOpts)); err != nil {
					_ = sendmsgRetry(sock, []byte("Sptrace follow children: "+err.Error()), nil)
					os.Exit(127)
				}
				_ = sendmsgRetry(sock, []byte("R"+strconv.Itoa(rootPid)), nil)
				randBytes := recvSeedReply(sock)
				if err := patchAuxv(tid, randBytes); err != nil {
					_ = sendmsgRetry(sock, []byte("W"+err.Error()), nil)
				}
				_ = sendmsgRetry(sock, []byte("D"), nil)
			} else {
				var randBytes []byte
				if sendmsgRetry(sock, []byte("X"+strconv.Itoa(tid)), nil) == nil {
					randBytes = recvSeedReply(sock)
				}
				_ = patchAuxv(tid, randBytes)
			}
			cont(tid, 0)
		case event == unix.PTRACE_EVENT_STOP:
			switch sig {
			case unix.SIGSTOP, unix.SIGTSTP, unix.SIGTTIN, unix.SIGTTOU:
				_ = ptraceCall(unix.PTRACE_LISTEN, tid, 0, 0)
			default:
				cont(tid, 0)
			}
		case sig == unix.SIGTRAP && event != 0:
			cont(tid, 0)
		default:
			cont(tid, int(sig))
		}
	}
}

func recvSeedReply(sock int) []byte {
	var b [16]byte
	for {
		n, _, _, _, err := unix.Recvmsg(sock, b[:], nil, 0)
		if err == unix.EINTR {
			continue
		}
		if err != nil || n != 16 {
			return nil
		}
		return b[:]
	}
}

func installFilter(clock bool) (int, error) {
	if auditArch == 0 {
		return -1, fmt.Errorf("no kernel shim on %s", runtime.GOARCH)
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return -1, fmt.Errorf("no_new_privs: %w", err)
	}
	f := filter(clock)
	prog := unix.SockFprog{Len: uint16(len(f)), Filter: &f[0]}
	flags := uintptr(unix.SECCOMP_FILTER_FLAG_NEW_LISTENER | unix.SECCOMP_FILTER_FLAG_WAIT_KILLABLE_RECV)
	fd, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, flags, uintptr(unsafe.Pointer(&prog)))
	if errno == unix.EINVAL {
		fd, _, errno = unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_NEW_LISTENER, uintptr(unsafe.Pointer(&prog)))
	}
	if errno != 0 {
		return -1, fmt.Errorf("seccomp: %w", errno)
	}
	return int(fd), nil
}

func filter(clock bool) []unix.SockFilter {
	const (
		load                    = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS
		ret                     = unix.BPF_RET | unix.BPF_K
		allow                   = unix.SECCOMP_RET_ALLOW
		notify                  = unix.SECCOMP_RET_USER_NOTIF
		offNr, offArch, offArg0 = 0, 4, 16
	)
	stmt := func(code uint16, k uint32) unix.SockFilter { return unix.SockFilter{Code: code, K: k} }
	is := func(k uint32) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jt: 0, Jf: 1, K: k}
	}
	f := []unix.SockFilter{
		stmt(load, offArch), is(auditArch), stmt(unix.BPF_JMP|unix.BPF_JA, 1), stmt(ret, allow),
		stmt(load, offNr),
		is(uint32(sysGetrandom)), stmt(ret, notify),
	}
	if clock {
		f = append(f, is(uint32(sysGettimeofday)), stmt(ret, notify))
		if sysTime >= 0 {
			f = append(f, is(uint32(sysTime)), stmt(ret, notify))
		}
		f = append(f,
			is(uint32(sysClockGettime)), stmt(unix.BPF_JMP|unix.BPF_JA, 1), stmt(ret, allow),
			stmt(load, offArg0),
			is(unix.CLOCK_REALTIME), stmt(ret, notify),
			is(unix.CLOCK_REALTIME_COARSE), stmt(ret, notify),
		)
	}
	return append(f, stmt(ret, allow))
}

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
		cmd.Env = append(os.Environ(), probeVar+"=1")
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
	if auditArch == 0 {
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
	cmd.Env = append(cmd.Env, traceVar+"="+strconv.Itoa(2+len(cmd.ExtraFiles))+","+clockFlag)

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
			if err := sendmsgRetry(sock, ss.root.read(16), nil); err != nil {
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

const (
	atNull, atIgnore, atRandom, atSysinfoEHDR = 0, 1, 25, 33
)

func patchAuxv(pid int, randBytes []byte) error {
	if wide, err := is64Bit(pid); err != nil || !wide {
		return err
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return err
	}
	i := bytes.LastIndexByte(stat, ')')
	fields := strings.Fields(string(stat[i+1:]))
	if len(fields) < 26 {
		return fmt.Errorf("short /proc/%d/stat", pid)
	}
	sp, err := strconv.ParseUint(fields[25], 10, 64)
	if err != nil {
		return err
	}
	mem, err := os.OpenFile("/proc/"+strconv.Itoa(pid)+"/mem", os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer mem.Close()
	word := func(addr uint64) (uint64, error) {
		var b [8]byte
		if _, err := mem.ReadAt(b[:], int64(addr)); err != nil {
			return 0, err
		}
		return binary.LittleEndian.Uint64(b[:]), nil
	}
	argc, err := word(sp)
	if err != nil {
		return err
	}
	p := sp + 8*(argc+2)
	for {
		v, err := word(p)
		if err != nil {
			return err
		}
		p += 8
		if v == 0 {
			break
		}
	}
	for ; ; p += 16 {
		typ, err := word(p)
		if err != nil {
			return err
		}
		switch typ {
		case atNull:
			return nil
		case atRandom:
			if len(randBytes) == 16 {
				addr, err := word(p + 8)
				if err != nil {
					return err
				}
				if _, err := mem.WriteAt(randBytes, int64(addr)); err != nil {
					return err
				}
			}
		case atSysinfoEHDR:
			var b [8]byte
			binary.LittleEndian.PutUint64(b[:], atIgnore)
			if _, err := mem.WriteAt(b[:], int64(p)); err != nil {
				return err
			}
		}
	}
}

func is64Bit(pid int) (bool, error) {
	var regs [1024]byte
	iov := unix.Iovec{Base: &regs[0]}
	iov.SetLen(len(regs))
	if _, _, errno := unix.Syscall6(unix.SYS_PTRACE, unix.PTRACE_GETREGSET, uintptr(pid), unix.NT_PRSTATUS, uintptr(unsafe.Pointer(&iov)), 0, 0); errno != 0 {
		return false, fmt.Errorf("read registers: %w", errno)
	}
	return iov.Len > 128, nil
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
		if sendmsgRetry(sv.execSock, b, nil) == nil {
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
	case sysGetrandom:
		size := int(min(args[1], 1<<20))
		s, worker := sv.streamOf(int(n.Pid))
		out, addr, resp.Val = s.getrandom(size, uint32(args[2]), worker), args[0], int64(size)
	case sysClockGettime:
		now := sv.clock()
		out, addr = make([]byte, 16), args[1]
		binary.LittleEndian.PutUint64(out, uint64(now.Unix()))
		binary.LittleEndian.PutUint64(out[8:], uint64(now.Nanosecond()))
	case sysGettimeofday:
		if args[1] != 0 {
			_ = sv.write(n, args[1], make([]byte, 8))
		}
		if args[0] != 0 {
			now := sv.clock()
			out, addr = make([]byte, 16), args[0]
			binary.LittleEndian.PutUint64(out, uint64(now.Unix()))
			binary.LittleEndian.PutUint64(out[8:], uint64(now.Nanosecond()/1000))
		}
	case sysTime:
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
