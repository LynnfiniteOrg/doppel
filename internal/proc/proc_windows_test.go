package proc

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestHelperProcess(t *testing.T) {
	switch os.Getenv("DOPPEL_PROC_HELPER") {
	case "parent":
		exe, _ := os.Executable()
		cmd := exec.Command(exe, "-test.run=^TestHelperProcess$")
		cmd.Env = append(os.Environ(), "DOPPEL_PROC_HELPER=grandchild")
		if err := cmd.Start(); err != nil {
			fmt.Println("start grandchild:", err)
			os.Exit(1)
		}
		fmt.Printf("grandchild %d\n", cmd.Process.Pid)
		os.Exit(0)
	case "grandchild":
		time.Sleep(time.Hour)
		os.Exit(0)
	}
}

func TestStopEndsGrandchildren(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	env := append(os.Environ(), "DOPPEL_PROC_HELPER=parent")
	p, err := Start([]string{exe, "-test.run=^TestHelperProcess$"}, "", env, out, nil)
	if err != nil {
		t.Fatal(err)
	}

	if code, err := p.Wait(); code != 0 || err != nil {
		t.Fatalf("parent exited with %d, %v", code, err)
	}
	b, _ := os.ReadFile(out.Name())
	var pid uint32
	for _, line := range strings.Split(string(b), "\n") {
		if _, err := fmt.Sscanf(line, "grandchild %d", &pid); err == nil {
			break
		}
	}
	if pid == 0 {
		t.Fatalf("no grandchild pid in output:\n%s", b)
	}

	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if s, _ := windows.WaitForSingleObject(h, 0); s != uint32(windows.WAIT_TIMEOUT) {
		t.Fatal("grandchild exited before Stop")
	}
	p.Stop(time.Second)
	if s, _ := windows.WaitForSingleObject(h, 0); s != windows.WAIT_OBJECT_0 {
		windows.TerminateProcess(h, 1)
		t.Fatal("grandchild still running after Stop")
	}
}
