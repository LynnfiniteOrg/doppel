package kernelstub

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	TraceVar = "DOPPEL_INTERNAL_KERNEL_TRACE"
	execVar  = "DOPPEL_INTERNAL_KERNEL_EXEC"
	ProbeVar = "DOPPEL_INTERNAL_KERNEL_PROBE"
)

var (
	SysGetrandom, SysClockGettime, SysGettimeofday, SysTime int
	AuditArch                                               uint32
)

func init() {
	switch runtime.GOARCH {
	case "amd64":
		SysGetrandom, SysClockGettime, SysGettimeofday, SysTime = 318, 228, 96, 201
		AuditArch = unix.AUDIT_ARCH_X86_64
	case "arm64":
		SysGetrandom, SysClockGettime, SysGettimeofday, SysTime = 278, 113, 169, -1
		AuditArch = unix.AUDIT_ARCH_AARCH64
	}
	if v, ok := os.LookupEnv(TraceVar); ok {
		tracer(v)
	}
	if v, ok := os.LookupEnv(execVar); ok {
		helper(v)
	}
	if _, ok := os.LookupEnv(ProbeVar); ok {
		buf := make([]byte, 8)
		if _, err := unix.Getrandom(buf, 0); err != nil {
			fmt.Fprintln(os.Stderr, "getrandom:", err)
			os.Exit(1)
		}
		fmt.Println(time.Now().UnixNano())
		os.Exit(0)
	}
}

func SendmsgRetry(fd int, p, oob []byte) error {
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
		_ = SendmsgRetry(sock, []byte("S"+err.Error()), nil)
		os.Exit(127)
	}
	if err := SendmsgRetry(sock, []byte("F"), unix.UnixRights(listener)); err != nil {
		_ = SendmsgRetry(sock, []byte("Ssendmsg listener: "+err.Error()), nil)
		os.Exit(127)
	}
	unix.Close(listener)
	err = unix.Exec(os.Args[1], os.Args[2:], env)
	errno, ok := err.(syscall.Errno)
	if !ok {
		errno = unix.ENOEXEC
	}
	_ = SendmsgRetry(sock, []byte("E"+strconv.Itoa(int(errno))), nil)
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
		_ = SendmsgRetry(sock, []byte("S"+err.Error()), nil)
		os.Exit(127)
	}
	var readyPipe [2]int
	if err := unix.Pipe2(readyPipe[:], unix.O_CLOEXEC); err != nil {
		unix.Close(dupSock)
		unix.Close(syncPipe[0])
		unix.Close(syncPipe[1])
		_ = SendmsgRetry(sock, []byte("S"+err.Error()), nil)
		os.Exit(127)
	}
	sockFile := os.NewFile(uintptr(dupSock), "kernel-shim-helper")
	syncReadFile := os.NewFile(uintptr(syncPipe[0]), "kernel-shim-sync")
	readyWriteFile := os.NewFile(uintptr(readyPipe[1]), "kernel-shim-ready")
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, TraceVar+"=") {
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
		_ = SendmsgRetry(sock, []byte("S"+err.Error()), nil)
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
		_ = SendmsgRetry(sock, []byte("Sptrace seize: "+err.Error()), nil)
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
				_ = SendmsgRetry(sock, []byte("Swait: "+err.Error()), nil)
			}
			os.Exit(127)
		}
		if ws.Exited() || ws.Signaled() {
			if tid == rootPid {
				if firstExec {
					if ws.Exited() {
						_ = SendmsgRetry(sock, []byte(fmt.Sprintf("Shelper exited with status %d before exec", ws.ExitStatus())), nil)
					} else {
						_ = SendmsgRetry(sock, []byte(fmt.Sprintf("Shelper killed by signal %v before exec", ws.Signal())), nil)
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
					_ = SendmsgRetry(sock, []byte("Sptrace follow children: "+err.Error()), nil)
					os.Exit(127)
				}
				_ = SendmsgRetry(sock, []byte("R"+strconv.Itoa(rootPid)), nil)
				randBytes := recvSeedReply(sock)
				if err := patchAuxv(tid, randBytes); err != nil {
					_ = SendmsgRetry(sock, []byte("W"+err.Error()), nil)
				}
				_ = SendmsgRetry(sock, []byte("D"), nil)
			} else {
				var randBytes []byte
				if SendmsgRetry(sock, []byte("X"+strconv.Itoa(tid)), nil) == nil {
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
	if AuditArch == 0 {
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
		stmt(load, offArch), is(AuditArch), stmt(unix.BPF_JMP|unix.BPF_JA, 1), stmt(ret, allow),
		stmt(load, offNr),
		is(uint32(SysGetrandom)), stmt(ret, notify),
	}
	if clock {
		f = append(f, is(uint32(SysGettimeofday)), stmt(ret, notify))
		if SysTime >= 0 {
			f = append(f, is(uint32(SysTime)), stmt(ret, notify))
		}
		f = append(f,
			is(uint32(SysClockGettime)), stmt(unix.BPF_JMP|unix.BPF_JA, 1), stmt(ret, allow),
			stmt(load, offArg0),
			is(unix.CLOCK_REALTIME), stmt(ret, notify),
			is(unix.CLOCK_REALTIME_COARSE), stmt(ret, notify),
		)
	}
	return append(f, stmt(ret, allow))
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
