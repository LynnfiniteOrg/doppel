package symlink

import (
	"os"
	"testing"
)

func Make(t testing.TB, target, link string) {
	t.Helper()
	err := os.Symlink(target, link)
	if err == nil {
		return
	}
	if privilegeNotHeld(err) {
		t.Skipf("cannot create symbolic links: enable Windows Developer Mode (Settings > System > For developers) or run elevated: %v", err)
	}
	t.Fatal(err)
}

func TryMake(target, link string) bool {
	return os.Symlink(target, link) == nil
}
