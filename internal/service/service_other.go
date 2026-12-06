//go:build !darwin && !windows && !linux

package service

import (
	"errors"
	"runtime"
)

type osManager struct{}

var errUnsupported = errors.New("the background app isn't available on " + runtime.GOOS)

func (osManager) Supported() (bool, string) {
	return false, "the background app isn't available on " + runtime.GOOS
}
func (osManager) Install(string) error                         { return errUnsupported }
func (osManager) Uninstall() error                             { return nil }
func (osManager) Status() (installed, running bool, err error) { return false, false, nil }
func (osManager) Restart() error                               { return errUnsupported }
