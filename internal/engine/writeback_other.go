//go:build !linux

package engine

func startSQLiteWriteback(string, []string, bool) func() { return func() {} }
