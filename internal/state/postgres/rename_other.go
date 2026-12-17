//go:build unix && !linux && !darwin

package postgres

func renameNoReplace(src, dst string) error {
	return renameClaimed(src, dst)
}
