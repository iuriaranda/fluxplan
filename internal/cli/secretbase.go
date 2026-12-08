package cli

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const baseCopyPrefix = "fluxplan-base-"

func sweepBaseCopies(root string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-time.Hour)
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), baseCopyPrefix) {
			continue
		}
		path := filepath.Join(root, entry.Name())
		info, err := os.Lstat(path)
		if err == nil && info.IsDir() && info.ModTime().Before(cutoff) {
			_ = os.RemoveAll(path)
		}
	}
}

// watchBaseCopy handles at most one signal and waits for the watcher to stop.
func watchBaseCopy(signals <-chan os.Signal, cleanup func(), exit func(int)) func() {
	stopped := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-stopped:
		case sig := <-signals:
			switch sig {
			case syscall.SIGINT, syscall.SIGTERM:
				cleanup()
				exit(128 + int(sig.(syscall.Signal)))
			}
		}
	}()
	return func() {
		close(stopped)
		<-done
	}
}
