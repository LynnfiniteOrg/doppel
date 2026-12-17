package proc

import "testing"

func TestReservePortIsExclusive(t *testing.T) {
	seen := map[int]bool{}
	var releases []func()
	for i := 0; i < 50; i++ {
		port, release, err := ReservePort()
		if err != nil {
			t.Fatal(err)
		}
		if port < 20000 || port >= 32000 || seen[port] {
			t.Fatalf("port %d out of range or handed out twice", port)
		}
		seen[port] = true
		releases = append(releases, release)
	}
	for _, r := range releases {
		r()
	}
}
