//go:build !linux

package appidle

type dirWatch struct{}

func watchDir(string) *dirWatch { return nil }

func (*dirWatch) changed() bool { return true }

func (*dirWatch) close() {}
