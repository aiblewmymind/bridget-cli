// Command bridget links one folder on this computer to the user's shared context.
package main

import (
	"errors"
	"fmt"
	"os"
)

// exitErr carries a process exit code out of a command.
type exitErr struct {
	code int
	msg  string
}

func (e *exitErr) Error() string { return e.msg }

func exitWith(code int, msg string) error { return &exitErr{code: code, msg: msg} }

func main() {
	cleanupOldBinary()
	root := newRoot()
	err := root.Execute()
	os.Exit(exitCode(err))
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var e *exitErr
	if errors.As(err, &e) {
		if e.msg != "" {
			fmt.Fprintln(os.Stderr, e.msg)
		}
		return e.code
	}
	fmt.Fprintln(os.Stderr, err.Error())
	return 1
}
