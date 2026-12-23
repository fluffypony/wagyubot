package main

import (
	"io"
	"os"
	"runtime/debug"
	"sync"
)

const (
	logName  = "wagyubot.log"
	logLimit = 5 << 20
)

// logFile is the bot's log. When it is full it becomes wagyubot.log.old and a new one
// begins. A crash writes its report into it too.
type logFile struct {
	mu    sync.Mutex
	path  string
	limit int64
	size  int64
	f     *os.File
}

func openLog(path string, limit int64) (*logFile, error) {
	l := &logFile{path: path, limit: limit}
	return l, l.open()
}

func (l *logFile) open() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	l.f, l.size = f, st.Size()
	return debug.SetCrashOutput(f, debug.CrashOptions{})
}

func (l *logFile) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.size > 0 && l.size+int64(len(p)) > l.limit {
		// Windows renames no open file, and the crash report has the file open too.
		_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
		_ = l.f.Close()
		// If the old one cannot be moved, the same file grows on: better than no log.
		_ = os.Rename(l.path, l.path+".old")
		if err := l.open(); err != nil {
			return 0, err
		}
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err
}

func (l *logFile) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
	return l.f.Close()
}

// lossy is a writer whose errors do not matter: a terminal that went away must not
// stop the log.
type lossy struct{ w io.Writer }

func (l lossy) Write(p []byte) (int, error) {
	_, _ = l.w.Write(p)
	return len(p), nil
}
