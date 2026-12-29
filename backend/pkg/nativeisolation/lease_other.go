//go:build !linux && !darwin

package nativeisolation

import (
	"errors"
	"net/http"
)

var unsupported = errors.New("shared native isolation is unsupported on this platform")

func Check(string) error                                           { return unsupported }
func Init() error                                                  { return unsupported }
func Prepare(string, string, string, http.Handler) (*Lease, error) { return nil, unsupported }
func (*Lease) Commit() error                                       { return unsupported }
func (*Lease) WaitStarted() error                                  { return unsupported }
func (*Lease) Start() error                                        { return unsupported }
func (*Lease) Stop() error                                         { return unsupported }
func (*Lease) Abort()                                              {}
func (*Lease) Revoke()                                             {}
