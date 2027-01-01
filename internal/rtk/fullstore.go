package rtk

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
)

// fullOutputDir is where compacted results keep their uncompacted original.
// It sits next to the rtk history database, so a compacted result can be
// fetched back by path without re-running the command that produced it.
func fullOutputDir() string {
	return filepath.Join(os.TempDir(), "ksh-rtk", "full")
}

// storeFull writes the uncompacted output under a content-addressed name and
// storeFull writes the uncompacted output under a content-addressed name and
// returns its path. The same output always lands on the same path, so a
// repeated compaction of the same result overwrites instead of accumulating.
// A write failure is not an error worth failing the tool call over: the
// caller falls back to the re-run hint. The write goes through a temp file
// and a rename, so a crash or a concurrent writer of the same output never
// leaves a torn file at the content-addressed path. Output may carry
// secrets, so the directory and the file stay owner-only.
func storeFull(original string) (string, bool) {
	sum := sha256.Sum256([]byte(original))
	path := filepath.Join(fullOutputDir(), hex.EncodeToString(sum[:])[:12]+".log")
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", false
	}
	// MkdirAll leaves an existing directory alone, so tighten one an older
	// run created with looser permissions.
	_ = os.Chmod(dir, 0o700)
	tmp, err := os.CreateTemp(dir, ".full-*")
	if err != nil {
		return "", false
	}
	tmpName := tmp.Name()
	if _, err := tmp.WriteString(original); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", false
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return "", false
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return "", false
	}
	return path, true
}
