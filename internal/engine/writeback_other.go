//go:build !linux

package engine

func startSQLiteWriteback(string, []string) func() { return func() {} }
