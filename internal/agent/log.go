package agent

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/paths"
	"gopkg.in/natefinch/lumberjack.v2"
)

// Log rotation: the newest 1 MB in agent.log plus two rotated backups,
// uncompressed (lumberjack). The log holds paths and outcomes only, never file contents. The
// OS's capture of standard output and error is a separate file (service.OutputLog), so
// rotation never fights the service manager's open handle.
const (
	LogMaxMB      = 1
	LogMaxBackups = 2
)

// LogPath is ~/.amplifiers/logs/agent.log.
func LogPath() string { return filepath.Join(paths.Root(), "logs", "agent.log") }

// Log is the background app's line log. A nil *Log discards; write errors are dropped
// (logging never stops the loop). lumberjack is safe for concurrent use.
type Log struct {
	w   *lumberjack.Logger
	now func() time.Time
}

// OpenLog opens the rotated log at path (the file is created on the first line).
func OpenLog(path string) *Log {
	return &Log{
		w:   &lumberjack.Logger{Filename: path, MaxSize: LogMaxMB, MaxBackups: LogMaxBackups, Compress: false},
		now: time.Now,
	}
}

// Printf writes one timestamped line.
func (l *Log) Printf(format string, a ...any) {
	if l == nil {
		return
	}
	_, _ = l.w.Write([]byte(l.now().UTC().Format(time.RFC3339) + " " + fmt.Sprintf(format, a...) + "\n"))
}

// Close closes the file.
func (l *Log) Close() error {
	if l == nil {
		return nil
	}
	return l.w.Close()
}
